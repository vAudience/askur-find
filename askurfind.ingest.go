// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/itsatony/go-cuserr"
)

// Ingester runs the parse → chunk → embed → store pipeline for a memory folder.
type Ingester struct {
	store    *Store
	embed    EmbeddingProvider
	chunkCfg ChunkingConfig
	embedCfg EmbeddingConfig // stamps embed_model/embed_dim on successfully embedded chunks
	// probeCfg drives the similarity probe. It stays off for a bulk sync
	// (see WithProbe).
	probeCfg ProbeConfig
	// eventsCfg arms *.jsonl event ingest (see WithEvents); zero = disabled.
	eventsCfg      EventsConfig
	onUnknownField string
}

// NewIngester builds an Ingester. embedCfg supplies the model/dimension stamps
// written next to each vector (the BackfillEmbeddings re-embed predicate).
func NewIngester(store *Store, embed EmbeddingProvider, chunkCfg ChunkingConfig, embedCfg EmbeddingConfig) *Ingester {
	return &Ingester{store: store, embed: embed, chunkCfg: chunkCfg, embedCfg: embedCfg}
}

// WithProbe turns on the similarity probe for this ingester.
func (ing *Ingester) WithProbe(cfg ProbeConfig) *Ingester {
	ing.probeCfg = cfg
	return ing
}

// IngestReport summarizes a sync run. Issues are always reported, never dropped.
type IngestReport struct {
	Ingested   int `json:"ingested"`
	Skipped    int `json:"skipped"` // unchanged (hash match)
	Deleted    int `json:"deleted"` // vanished files (reconcile only)
	ChunkCount int `json:"chunk_count"`
	// PendingEmbeds counts chunks stored WITHOUT a vector because the embedder
	// failed (per-memo isolation — one memo's embed failure never aborts the
	// run or poisons the batch). They are lexically retrievable immediately;
	// BackfillEmbeddings heals them. NOT an Issue: the memo itself is valid.
	PendingEmbeds int         `json:"pending_embeds"`
	Issues        []MemoIssue `json:"issues"`
	// NearDuplicates reports ingested memos whose normalized chunk fingerprints
	// collide with existing ACTIVE memos (exact-tier dedup). REPORT-ONLY:
	// files are the source of truth, nothing is dropped or hidden — acting on a
	// duplicate is the caller's decision.
	NearDuplicates []NearDupPair `json:"near_duplicates,omitempty"`
	// SimilarFlags reports new memos whose vectors are very similar to those of
	// existing active memos (similarity probe, IngestFile only).
	SimilarFlags []SimilarFlag `json:"similar_flags,omitempty"`
	// Events summarizes the *.jsonl side of the run (nil when the collection
	// does not enable events).
	Events *EventIngestReport `json:"events,omitempty"`
}

// HasIssues reports whether any memo file or event line failed to ingest, or
// an event file was refused.
func (r *IngestReport) HasIssues() bool {
	return len(r.Issues) > 0 || (r.Events != nil && (len(r.Events.Issues) > 0 || len(r.Events.Refused) > 0))
}

// HasRefusals reports whether an event file was refused (indexed prefix
// changed, segment-id conflict) — an integrity finding, not a formatting one.
func (r *IngestReport) HasRefusals() bool { return r.Events != nil && len(r.Events.Refused) > 0 }

// SyncFolder ingests all *.memo.md under folder, skipping files whose content is
// unchanged since last ingest. When deleteVanished is true (reconcile), memos
// whose files no longer exist on disk are removed. Malformed files are collected
// into the report and skipped — never silently dropped.
//
// With events armed (WithEvents) it also ingests every *.jsonl incrementally;
// a refused event file lands in report.Events.Refused (the rest of the run
// continues), and reconcile drops the segments whose files vanished — the
// index then holds no plaintext of a rotated-away segment.
func (ing *Ingester) SyncFolder(ctx context.Context, folder string, deleteVanished bool) (*IngestReport, error) {
	found, err := collectFiles(folder)
	if err != nil {
		return nil, wrapFolderInvalidError(err, folder)
	}
	known, err := ing.store.KnownMemos(ctx)
	if err != nil {
		return nil, err
	}

	report := &IngestReport{Issues: found.memoIssues}
	if ing.eventsCfg.Enabled {
		report.Issues = append(report.Issues, found.eventIssues...)
	}
	seen := make(map[string]bool, len(found.memos))
	for _, path := range found.memos {
		seen[path] = true
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := ing.ingestOne(ctx, folder, path, known, report); err != nil {
			return nil, err
		}
	}

	if deleteVanished {
		if err := ing.deleteVanished(ctx, known, seen, report); err != nil {
			return nil, err
		}
	}
	if ing.eventsCfg.Enabled {
		if err := ing.syncEventFiles(ctx, folder, found.events, deleteVanished, report); err != nil {
			return nil, err
		}
	}
	return report, nil
}

// syncEventFiles ingests every event file and, on reconcile, drops segments
// whose file is gone from the folder.
func (ing *Ingester) syncEventFiles(ctx context.Context, folder string, paths []string, deleteVanished bool, report *IngestReport) error {
	report.Events = &EventIngestReport{}
	seen := make(map[string]bool, len(paths))
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		seen[segmentIDOf(path)] = true
		if err := ing.ingestEventFile(ctx, folder, path, report.Events); err != nil {
			if !isRefusal(err) {
				return err
			}
			report.Events.Refused = append(report.Events.Refused, refusalOf(err, path))
		}
	}
	if !deleteVanished {
		return nil
	}
	states, err := ing.store.eventFileStates(ctx, false)
	if err != nil {
		return err
	}
	var gone []string
	for _, st := range states {
		if !seen[st.Segment] {
			gone = append(gone, st.Segment)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	n, err := ing.store.deleteEventSegments(ctx, gone)
	if err != nil {
		return err
	}
	report.Events.Deleted = n
	return nil
}

func (ing *Ingester) ingestOne(ctx context.Context, folder, path string, known map[string]MemoRecord, report *IngestReport) error {
	raw, err := readRegular(path, noLimit)
	if err != nil {
		return wrapMemoUnreadableError(err, path)
	}
	hash := contentHash(string(raw))
	prev, isKnown := known[path]
	if isKnown && prev.Hash == hash {
		report.Skipped++
		return nil
	}
	// refuse reports why a file is not indexed. What the index held of its
	// earlier content goes: the file no longer says it.
	refuse := func(issue MemoIssue) error {
		if isKnown {
			removed, err := ing.store.deleteMemoOfPath(ctx, prev.MemoID, path)
			if err != nil {
				return err
			}
			if removed {
				issue.Detail += issueEarlierRemoved
			}
		}
		report.Issues = append(report.Issues, issue)
		return nil
	}

	fm, body, issue := parseMemoBytes(raw, path)
	if issue != nil {
		return refuse(*issue)
	}
	holder, err := ing.idHolder(ctx, folder, path, fm.ID)
	if err != nil {
		return err
	}
	if holder != "" {
		return refuse(MemoIssue{Path: path, Field: issueFieldID, Detail: fmt.Sprintf(fmtIssueIDTaken, fm.ID, holder)})
	}
	parsed := &ParsedMemo{Frontmatter: *fm, Body: body, Path: path}
	chunks := ChunkMemo(parsed, ing.chunkCfg)
	if len(chunks) == 0 {
		return refuse(MemoIssue{Path: path, Field: "body", Detail: "memo has no chunkable content"})
	}
	subpath := deriveSubpath(folder, path)
	for i := range chunks {
		chunks[i].Subpath = subpath
	}

	texts := make([]string, len(chunks))
	for i := range chunks {
		texts[i] = chunks[i].Text
	}
	// Embed-failure isolation (per memo): an embedder outage must not abort the
	// run — the memo is stored with NULL vectors + empty stamps (lexical works
	// immediately, BackfillEmbeddings heals later) and counted as pending. This
	// is a degradation, not a memo Issue: the memo itself is valid.
	//
	// Memos that are not active (held, tombstoned, superseded, archived) are not
	// embedded: retrieval leaves them out anyway. They do not count as pending
	// either; if one becomes active again, the backfill finds its missing vector.
	vectorByID, pending := map[string][]float32{}, 0
	if fm.Status == MemoStatusActive && ing.embed != nil {
		vectorByID, pending, err = ing.embedChunks(ctx, chunks, texts)
		if err != nil {
			return err
		}
	}

	// Similarity probe: NEW active memos only (a changed known file is
	// an edit, not new knowledge), armed only on the single-file path, and
	// BEFORE IngestMemo so the memo's own new chunks cannot self-match.
	// probeSimilar degrades internally — it can never fail this write.
	if !isKnown && fm.Status == MemoStatusActive {
		report.SimilarFlags = append(report.SimilarFlags, ing.probeSimilar(ctx, fm.ID, vectorByID)...)
	}

	info, err := os.Stat(path)
	if err != nil {
		return wrapMemoUnreadableError(err, path)
	}
	mi := &MemoIngest{
		MemoID:     fm.ID,
		Path:       path,
		Mtime:      info.ModTime().Unix(),
		MemoHash:   hash,
		Supersedes: fm.Supersedes,
		Tags:       fm.Tags,
		Chunks:     chunks,
		Vectors:    vectorByID,
		EmbedModel: ing.embedCfg.Model,
		EmbedDim:   ing.embedCfg.Dimensions,
	}
	if isKnown && prev.MemoID != fm.ID {
		mi.FormerID = prev.MemoID
	}
	if err := ing.store.IngestMemo(ctx, mi); err != nil {
		return err
	}
	report.Ingested++
	report.ChunkCount += len(chunks)
	report.PendingEmbeds += pending
	// Exact duplicates are looked for among active memos only: a tombstoned
	// memo that equals its successor is expected.
	if fm.Status == MemoStatusActive {
		dups, err := ing.store.duplicateMemos(ctx, fm.ID)
		if err != nil {
			return err
		}
		report.NearDuplicates = append(report.NearDuplicates, dups...)
	}
	return nil
}

const (
	issueFieldID        = "id"
	fmtIssueIDTaken     = "id %s belongs to %s, which stays indexed"
	issueEarlierRemoved = " (its earlier content was removed from the index)"
)

// idHolder names the other file of the folder that has the memo id, or "" if
// there is none. A file that was moved, or now has another id, holds it no
// longer. Without this check a second file could take the place of the first
// without anyone being told.
func (ing *Ingester) idHolder(ctx context.Context, folder, path, memoID string) (string, error) {
	byID, err := ing.store.memoCurrentPathByID(ctx, []string{memoID})
	if err != nil {
		return "", err
	}
	holder, ok := byID[memoID]
	if !ok || holder == path || !insideFolder(folder, holder) {
		return "", nil
	}
	theirs, err := os.Lstat(holder)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", wrapMemoUnreadableError(err, holder)
	}
	// The same file under another spelling of the folder.
	if ours, err := os.Lstat(path); err == nil && os.SameFile(ours, theirs) {
		return "", nil
	}
	if !theirs.Mode().IsRegular() {
		return "", nil
	}
	memo, issue, err := ParseMemoFile(holder)
	if err != nil {
		return "", err
	}
	if issue != nil || memo.Frontmatter.ID != memoID {
		return "", nil
	}
	return holder, nil
}

// insideFolder reports whether a path of the index lies in the folder. In a copy
// of a folder the index still names the files of the original.
func insideFolder(folder, path string) bool {
	absFolder, err := filepath.Abs(folder)
	if err != nil {
		return false
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absFolder, absPath)
	return err == nil && filepath.IsLocal(rel)
}

// embedChunks embeds one memo's chunk texts. On embedder failure it returns an
// EMPTY vector map + the pending count (isolation); only a context cancellation
// propagates as an error so a shutdown still aborts the run promptly.
func (ing *Ingester) embedChunks(ctx context.Context, chunks []Chunk, texts []string) (map[string][]float32, int, error) {
	vecs, err := ing.embed.EmbedDocuments(ctx, texts)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, 0, wrapEmbedError(ctxErr, "context cancelled during embed")
		}
		// A wrong dimension is a permanent error of config and model, not an
		// outage. As "pending" it would be a backlog no backfill can ever drain
		// while health reports all well, so the run fails.
		if cuserr.IsErrorCode(err, errCodeDimMismatch) {
			return nil, 0, err
		}
		return map[string][]float32{}, len(chunks), nil
	}
	// A provider that returns the wrong number of vectors breaks its contract;
	// as "pending" that would go unnoticed.
	if len(vecs) != len(chunks) {
		return nil, 0, wrapEmbedError(fmt.Errorf(fmtErrBackfillCount, len(chunks), len(vecs)), "ingest embed count mismatch")
	}
	vectorByID := make(map[string][]float32, len(chunks))
	for i := range chunks {
		vectorByID[chunks[i].ID] = vecs[i]
	}
	return vectorByID, 0, nil
}

// deriveSubpath computes the memo's directory relative to the folder ("" at the
// root, slash-separated below it).
func deriveSubpath(folder, path string) string {
	rel, err := filepath.Rel(folder, path)
	if err != nil {
		return ""
	}
	dir := filepath.Dir(rel)
	if dir == "." {
		return ""
	}
	return filepath.ToSlash(dir)
}

func (ing *Ingester) deleteVanished(ctx context.Context, known map[string]MemoRecord, seen map[string]bool, report *IngestReport) error {
	var candidates []string
	for path, rec := range known {
		if !seen[path] {
			candidates = append(candidates, rec.MemoID)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	// A file moved to a new path has been ingested again under the same memo
	// id earlier in this run, so its row already points at the new path, while
	// `known` still lists the old one as unseen. Deleting by memo id alone
	// would remove the fresh row. So each candidate's current path is looked
	// up, and only ids whose row still points at a vanished path are deleted.
	currentByID, err := ing.store.memoCurrentPathByID(ctx, candidates)
	if err != nil {
		return err
	}
	var gone []string
	for _, id := range candidates {
		if cur, ok := currentByID[id]; ok && seen[cur] {
			continue // row already re-pointed at a live (moved-to) path
		}
		gone = append(gone, id)
	}
	if len(gone) == 0 {
		return nil
	}
	if err := ing.store.DeleteMemos(ctx, gone); err != nil {
		return err
	}
	report.Deleted = len(gone)
	return nil
}

// foundFiles are the files of a folder by their names. Those that are links or
// not regular files are not read; each is an issue, so that nobody waits for them.
type foundFiles struct {
	memos, events           []string
	memoIssues, eventIssues []MemoIssue
}

// collectFiles walks folder once for *.memo.md and *.jsonl files (lexical
// order — deterministic, so a segment-id conflict always refuses the same
// file).
//
// A collection folder that is itself a symlink is walked THROUGH the link
// (WalkDir never follows a symlinked root: it would report zero files and a
// reconcile would then drop the whole index). The trailing separator makes
// the root Lstat resolve the link while emitted paths keep the caller's
// spelling of the folder, so stored memo paths do not change.
func collectFiles(folder string) (*foundFiles, error) {
	found := &foundFiles{}
	root := folder
	if fi, lerr := os.Lstat(folder); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		root = folder + string(filepath.Separator)
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		switch {
		case len(path) > len(memoFileSuffix) && strings.HasSuffix(path, memoFileSuffix):
			if why := notRegular(d); why != "" {
				found.memoIssues = append(found.memoIssues, MemoIssue{Path: path, Field: issueFieldFile, Detail: why})
				return nil
			}
			found.memos = append(found.memos, path)
		case strings.HasSuffix(path, EventFileSuffix):
			if why := notRegular(d); why != "" {
				found.eventIssues = append(found.eventIssues, MemoIssue{Path: path, Field: issueFieldFile, Detail: why})
				return nil
			}
			found.events = append(found.events, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

// issueFieldFile is the field of an issue about the file itself.
const issueFieldFile = "file"

// ValidateFolder parses and validates every memo without embedding or storing.
// Used by the `validate` command.
func ValidateFolder(folder string) (*IngestReport, error) {
	found, err := collectFiles(folder)
	if err != nil {
		return nil, wrapFolderInvalidError(err, folder)
	}
	report := &IngestReport{Issues: found.memoIssues}
	for _, path := range found.memos {
		raw, err := readRegular(path, noLimit)
		if err != nil {
			return nil, wrapMemoUnreadableError(err, path)
		}
		if _, _, issue := parseMemoBytes(raw, path); issue != nil {
			report.Issues = append(report.Issues, *issue)
		} else {
			report.Ingested++ // reused as "valid" count for validate
		}
	}
	return report, nil
}
