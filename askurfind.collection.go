// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// Collection is the client facade: an open handle on one askur-find folder
// (config, SQLite store and embedding provider), valid until Close. Programs
// that embed the engine and the command line use the same calls.
//
// Single-writer rule: exactly one process may hold an open Collection on a
// folder that is being written. index.db runs in WAL mode, which gives one
// writer and many readers within one *sql.DB; writers in several processes
// run into SQLITE_BUSY. So do not run the command line on a folder that
// another process has open.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/itsatony/go-cuserr"
)

// fmtErrBackfillCount formats a provider contract violation: EmbedDocuments
// must return exactly one vector per input text.
const fmtErrBackfillCount = "expected %d embeddings, got %d"

// Collection is an open handle on an askur-find folder. Reads (Retrieve, List,
// Validate, Health) are safe from several goroutines of one process. Writes
// (Ingest, Reconcile) should be serialized by the caller: concurrent writers
// run into SQLITE_BUSY; they corrupt nothing, but they do not run in parallel
// either.
type Collection struct {
	folder string
	cfg    *Config
	store  *Store
	embed  EmbeddingProvider
}

// Open loads the folder's .askur-find.config, opens its index store, and builds
// the configured embedding provider. A server that is not on this machine has to
// be named in the environment (EnvAllowHosts). The returned Collection must be
// closed by the caller.
func Open(folder string) (*Collection, error) {
	cfg, err := LoadConfig(folder)
	if err != nil {
		return nil, err
	}
	embed, err := embedderFromConfig(cfg.Embedding)
	if err != nil {
		return nil, err
	}
	return openWithConfig(folder, cfg, embed)
}

// embedderFromConfig builds the configured provider: nil (lexical-only) for
// "none", a refusal for "external" (the host must supply it), the built-in
// OpenAI-compatible client otherwise.
func embedderFromConfig(cfg EmbeddingConfig) (EmbeddingProvider, error) {
	switch cfg.Provider {
	case EmbedProviderNone:
		return nil, nil
	case EmbedProviderExternal:
		return nil, newConfigInvalidError(nil, errDetailExternalProvider)
	default:
		address, err := checkServer(cfg.BaseURL)
		if err != nil {
			return nil, newConfigInvalidError(err, "embedding.base_url")
		}
		cfg.BaseURL = address
		return NewEmbedder(cfg), nil
	}
}

// errDetailExternalProvider explains why Open refuses an external provider.
const errDetailExternalProvider = "embedding.provider external: the host program must supply the provider via OpenWithEmbedder"

// OpenWithEmbedder is Open with an embedding provider of the caller: for tests
// (deterministic fakes), for programs that manage the provider themselves, and
// for hosts whose embedder is not an HTTP endpoint askur-find can reach
// (embedding.provider: external). An untyped nil provider opens the collection
// lexical-only whatever the config says: ingest stores no vectors, semantic
// and chain queries fail with ASKUR_FIND_EMBEDDER_ABSENT, hybrid ranks by words.
func OpenWithEmbedder(folder string, embed EmbeddingProvider) (*Collection, error) {
	cfg, err := LoadConfig(folder)
	if err != nil {
		return nil, err
	}
	return openWithConfig(folder, cfg, embed)
}

func openWithConfig(folder string, cfg *Config, embed EmbeddingProvider) (*Collection, error) {
	store, err := OpenStore(folder, cfg.Embedding.Dimensions)
	if err != nil {
		return nil, err
	}
	return &Collection{folder: folder, cfg: cfg, store: store, embed: embed}, nil
}

// Folder returns the collection's root folder path.
func (c *Collection) Folder() string { return c.folder }

// Config returns a copy of the loaded collection config, so that a caller who
// changes it cannot race with the facade's own reads.
func (c *Collection) Config() Config { return *c.cfg }

// HealthReport is the two-axis health surface: the index (SQLite)
// and the embedder are independent failure domains — lexical retrieval and
// ingest survive an embedder outage (chunks go pending), so a single boolean
// would either lie or over-page. PendingEmbeds counts active chunks awaiting
// (re-)embedding, the backlog BackfillEmbeddings would heal.
//
// LexicalOnly reports a collection opened without an embedder: the embedder
// axis then reads OK (nothing to be down) and PendingEmbeds is 0 (nothing
// could drain a backlog).
type HealthReport struct {
	LexicalOnly   bool   `json:"lexical_only,omitempty"`
	IndexOK       bool   `json:"index_ok"`
	IndexErr      string `json:"index_err,omitempty"`
	EmbedderOK    bool   `json:"embedder_ok"`
	EmbedderErr   string `json:"embedder_err,omitempty"`
	PendingEmbeds int    `json:"pending_embeds"`
}

// OK reports whether both axes are healthy (pending embeds alone are a
// degradation, not unhealth — lexical retrieval still works).
func (h HealthReport) OK() bool { return h.IndexOK && h.EmbedderOK }

// embedProber is the OPTIONAL probe capability on an embedding provider.
// Providers without it (deterministic test fakes) read as always-up.
type embedProber interface {
	Probe(ctx context.Context) error
}

// Health reports the health of the index and of the embedder. It may do I/O (a
// SQLite ping and one cheap HTTP probe); callers that need the answer often
// should cache it.
func (c *Collection) Health(ctx context.Context) HealthReport {
	rep := HealthReport{IndexOK: true, EmbedderOK: true, LexicalOnly: c.lexicalOnly()}
	if err := c.store.Ping(ctx); err != nil {
		rep.IndexOK = false
		rep.IndexErr = err.Error()
	} else if rep.LexicalOnly {
		return rep
	} else if n, err := c.store.countPendingEmbeds(ctx, c.cfg.Embedding.Model, c.cfg.Embedding.Dimensions); err != nil {
		rep.IndexOK = false
		rep.IndexErr = err.Error()
	} else {
		rep.PendingEmbeds = n
	}
	if prober, ok := c.embed.(embedProber); ok {
		if err := prober.Probe(ctx); err != nil {
			rep.EmbedderOK = false
			rep.EmbedderErr = err.Error()
		}
	}
	return rep
}

// NeedsReindex reports whether opening this collection dropped an incompatible
// previous index (schema-version rebuild). Run Reconcile to repopulate — the
// memo files are the source of truth, nothing is lost.
func (c *Collection) NeedsReindex() bool { return c.store.NeedsReindex() }

// Ingest walks the folder and (re-)indexes new/changed memos. Vanished
// memo files are left indexed — use Reconcile to drop them.
func (c *Collection) Ingest(ctx context.Context) (*IngestReport, error) {
	return c.newIngester().SyncFolder(ctx, c.folder, false)
}

// Reconcile is Ingest plus deletion of index entries whose memo files have
// vanished, plus a best-effort BackfillEmbeddings pass — the full folder⇄index
// resync. An embedder outage during backfill does NOT fail the reconcile (that
// is the designed-for degradation: chunks stay pending, truthfully reported);
// index/store errors DO propagate. The returned report's PendingEmbeds is the
// post-backfill TOTAL backlog (not just this run's), matching Health.
func (c *Collection) Reconcile(ctx context.Context) (*IngestReport, error) {
	report, err := c.newIngester().SyncFolder(ctx, c.folder, true)
	if err != nil {
		return nil, err
	}
	if c.lexicalOnly() {
		return report, nil
	}
	if _, err := c.BackfillEmbeddings(ctx); err != nil && !cuserr.IsErrorCode(err, errCodeEmbedFailed) {
		return nil, err
	}
	remaining, err := c.store.countPendingEmbeds(ctx, c.cfg.Embedding.Model, c.cfg.Embedding.Dimensions)
	if err != nil {
		return nil, err
	}
	report.PendingEmbeds = remaining
	return report, nil
}

// BackfillEmbeddings embeds every active chunk whose vector is missing OR
// stamped with a different model/dimension than the collection config pins —
// so an embedder outage heals and a model swap re-embeds the corpus
// incrementally, with dimension mixing impossible by construction. Idempotent:
// a second run backfills 0. Batches are bounded (the embed client's batch
// size) and each batch commits in its own transaction, so a mid-run failure
// keeps everything already embedded. Returns the number of chunks backfilled.
func (c *Collection) BackfillEmbeddings(ctx context.Context) (int, error) {
	if c.lexicalOnly() {
		return 0, nil
	}
	model, dim := c.cfg.Embedding.Model, c.cfg.Embedding.Dimensions
	total := 0
	for {
		pending, err := c.store.selectPendingChunks(ctx, model, dim, embedBatchSize)
		if err != nil {
			return total, err
		}
		if len(pending) == 0 {
			return total, nil
		}
		texts := make([]string, len(pending))
		for i, p := range pending {
			texts[i] = p.Text
		}
		vecs, err := c.embed.EmbedDocuments(ctx, texts)
		if err != nil {
			// Any provider failure becomes ASKUR_FIND_EMBED_FAILED, so that callers
			// can branch on the class whatever the provider is.
			return total, wrapEmbedError(err, "backfill embed batch")
		}
		if len(vecs) != len(pending) {
			return total, wrapEmbedError(fmt.Errorf(fmtErrBackfillCount, len(pending), len(vecs)), "backfill embedding count mismatch")
		}
		recs := make([]VectorRecord, len(pending))
		for i, p := range pending {
			recs[i] = VectorRecord{ChunkID: p.ChunkID, Vector: vecs[i]}
		}
		if err := c.store.updateChunkVectors(ctx, model, dim, recs); err != nil {
			return total, err
		}
		total += len(pending)
	}
}

// Stats returns statistics per sub-directory (memos, chunks, pending embeds).
func (c *Collection) Stats(ctx context.Context) ([]SubpathStats, error) {
	stats, err := c.store.statsBySubpath(ctx, c.cfg.Embedding.Model, c.cfg.Embedding.Dimensions)
	if err != nil {
		return nil, err
	}
	if c.lexicalOnly() {
		for i := range stats {
			stats[i].PendingEmbeds = 0
		}
	}
	return stats, nil
}

// lexicalOnly reports a collection without an embedding provider.
func (c *Collection) lexicalOnly() bool { return c.embed == nil }

func (c *Collection) newIngester() *Ingester {
	ing := NewIngester(c.store, c.embed, c.cfg.Chunking, c.cfg.Embedding)
	if c.cfg.Events.Enabled {
		ing = ing.WithEvents(c.cfg.Events, c.cfg.Validation.OnUnknownField)
	}
	return ing
}

// Retrieve runs a scored query. Zero-value Mode and TopK fall back to
// the collection config's retrieval defaults — the same defaulting the
// CLI applies, so library and CLI callers get identical behavior.
func (c *Collection) Retrieve(ctx context.Context, req RetrieveRequest) ([]ScoredChunk, error) {
	if req.Mode == "" {
		req.Mode = RetrieveMode(c.cfg.Retrieval.DefaultMode)
	}
	if req.TopK <= 0 {
		req.TopK = c.cfg.Retrieval.TopK
	}
	return NewRetriever(c.store, c.store, c.embed, c.cfg.Retrieval).Retrieve(ctx, req)
}

// List returns filtered memos without scoring. Limit 0 (unset) means
// DefaultListLimit; a negative limit means all of them.
func (c *Collection) List(ctx context.Context, req ListRequest) ([]Chunk, error) {
	switch {
	case req.Limit == 0:
		req.Limit = DefaultListLimit
	case req.Limit < 0:
		req.Limit = 0 // store contract: non-positive = no LIMIT clause
	}
	return c.store.List(ctx, req)
}

// Validate parses + validates every memo in the folder without touching
// the index or the embedder.
func (c *Collection) Validate() (*IngestReport, error) {
	return ValidateFolder(c.folder)
}

// Close releases the store handle. The Collection must not be used after.
func (c *Collection) Close() error {
	return c.store.Close()
}

// InitFolder creates the folder (if needed) and writes the starter
// .askur-find.config. It refuses to overwrite an existing config unless force
// is set. Returns the config file path.
func InitFolder(folder string, force bool) (string, error) {
	if err := os.MkdirAll(folder, dirPerm); err != nil {
		return "", wrapFolderInvalidError(err, folder)
	}
	path := ConfigPath(folder)
	if err := ownFile(path); err != nil {
		return "", wrapFolderInvalidError(err, folder)
	}
	how := os.O_WRONLY | os.O_CREATE | syscall.O_NOFOLLOW
	if force {
		how |= os.O_TRUNC
	} else {
		how |= os.O_EXCL
	}
	f, err := os.OpenFile(path, how, filePerm)
	if errors.Is(err, fs.ErrExist) {
		return "", newConfigExistsError(path)
	}
	if err != nil {
		return "", wrapFolderInvalidError(err, folder)
	}
	_, err = f.WriteString(defaultConfigTemplate)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", wrapFolderInvalidError(err, folder)
	}
	return path, nil
}

// IngestFile indexes exactly one memo file, which must live under the collection
// folder, without walking and hashing the whole folder the way Ingest and
// Reconcile do: write the memo, then index it. A file whose content hash is
// unchanged is skipped.
func (c *Collection) IngestFile(ctx context.Context, path string) (*IngestReport, error) {
	rel, err := filepath.Rel(c.folder, path)
	if err != nil || rel == parentDirPrefix || strings.HasPrefix(rel, parentDirPrefix+string(filepath.Separator)) {
		return nil, wrapFolderInvalidError(errFileOutsideCollection, path)
	}
	// The same once more with links resolved.
	if _, _, err := canonicalEventRel(c.folder, path); err != nil {
		return nil, wrapFolderInvalidError(errFileOutsideCollection, path)
	}
	known := map[string]MemoRecord{}
	if rec, ok, err := c.store.KnownMemo(ctx, path); err != nil {
		return nil, err
	} else if ok {
		known[path] = rec
	}
	report := &IngestReport{}
	// Only the single-file path runs the similarity probe; a bulk sync would
	// compare the whole collection with itself.
	if err := c.newIngester().WithProbe(c.cfg.Probe).ingestOne(ctx, c.folder, path, known, report); err != nil {
		return nil, err
	}
	return report, nil
}

// IngestEventFile incrementally indexes ONE event-log file (*.jsonl under the
// collection folder) — the hot path for a single appender that indexes its
// live segment after each append batch. Only complete lines past the indexed
// prefix are read; the prefix itself is re-hashed and must match (else
// ASKUR_FIND_SEGMENT_PREFIX_CHANGED, index untouched). Malformed lines are reported
// on report.Events.Issues and persisted (EventSegments); with events.strict
// the first one stops the file with ASKUR_FIND_EVENT_LINE_MALFORMED.
func (c *Collection) IngestEventFile(ctx context.Context, path string) (*IngestReport, error) {
	if !c.cfg.Events.Enabled {
		return nil, newEventsDisabledError(c.folder)
	}
	if _, _, err := canonicalEventRel(c.folder, path); err != nil {
		return nil, wrapFolderInvalidError(errFileOutsideCollection, path)
	}
	if !strings.HasSuffix(path, EventFileSuffix) {
		return nil, wrapEventFileError(errNotEventFile, path)
	}
	report := &IngestReport{Events: &EventIngestReport{}}
	if err := c.newIngester().ingestEventFile(ctx, c.folder, path, report.Events); err != nil {
		return nil, err
	}
	return report, nil
}

// DeleteEventSegments removes every indexed document of the given segments
// (segment id = event file basename without .jsonl), their incremental state
// and their recorded line issues — atomically. Use it for erasure and when a
// segment's plaintext goes away (rotation); a file still present is simply
// re-indexed from byte 0 by the next ingest, so delete + ingest IS the
// explicit rebuild after an ASKUR_FIND_SEGMENT_PREFIX_CHANGED refusal. Unknown ids are
// no-ops; returns how many segments existed. Rows leave the live index; see
// Compact for what remains in the database file.
func (c *Collection) DeleteEventSegments(ctx context.Context, segments ...string) (int, error) {
	if len(segments) == 0 {
		return 0, nil
	}
	return c.store.deleteEventSegments(ctx, segments)
}

// EventSegments lists every indexed event file's incremental state (offset,
// prefix hash, counts) with its persisted line issues.
func (c *Collection) EventSegments(ctx context.Context) ([]EventSegmentState, error) {
	return c.store.eventFileStates(ctx, true)
}

// Compact rewrites the index database so deleted rows stop occupying live
// pages: FTS5 merge, VACUUM, WAL checkpoint+truncate. It proves the deleted
// rows are gone from the SQLite file as SQLite sees it; it does NOT prove the
// bytes are gone from the storage medium (filesystem journal, SSD remapping,
// snapshots, backups); encrypt the disk where that matters. Takes an exclusive lock on the database for its duration.
func (c *Collection) Compact(ctx context.Context) error {
	return c.store.compact(ctx)
}

// parentDirPrefix marks a path that escaped the collection root.
const parentDirPrefix = ".."

// errFileOutsideCollection guards IngestFile against paths outside the
// collection folder.
var errFileOutsideCollection = errors.New("memo path is outside the collection folder")
