// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	_ "modernc.org/sqlite"
)

// Storage constants. The index DB is a rebuildable cache of the .memo.md files.
const (
	indexDBFilename = "index.db"
	sqliteDriver    = "sqlite"
	// One connection: writes need a single writer anyway, and it avoids busy
	// errors of SQLite.
	maxOpenConns = 1
	// inClauseBatch bounds `IN (...)` parameter count well under SQLite's
	// SQLITE_MAX_VARIABLE_NUMBER (32766 in modernc), leaving headroom for the few
	// fixed params (MATCH, LIMIT) in lexical/vector queries.
	inClauseBatch = 512
)

// schemaDDL creates the full schema, with eventSchemaDDL.
// chunks.vector may be NULL: the embedding is pending (the embedder was down at
// ingest); lexical retrieval works at once and BackfillEmbeddings fills it in.
// embed_model and embed_dim say which model produced a vector, so that a change
// of model embeds anew step by step and dimensions are never mixed.
// norm_hash is the fingerprint for exact duplicates; NULL = text too short
// (dedupMinNormChars).
const schemaDDL = `
CREATE TABLE IF NOT EXISTS memos (
  memo_id TEXT PRIMARY KEY, path TEXT NOT NULL, mtime INTEGER NOT NULL,
  memo_hash TEXT NOT NULL, supersedes TEXT NOT NULL, tags TEXT NOT NULL,
  doc_kind TEXT NOT NULL DEFAULT 'memo'
);
CREATE TABLE IF NOT EXISTS chunks (
  chunk_id TEXT PRIMARY KEY,
  memo_id TEXT NOT NULL REFERENCES memos(memo_id) ON DELETE CASCADE,
  seq INTEGER NOT NULL, heading_path TEXT NOT NULL, text TEXT NOT NULL,
  content_hash TEXT NOT NULL, source_kind TEXT NOT NULL, origin TEXT NOT NULL,
  scope TEXT NOT NULL, scope_ref TEXT NOT NULL, memory_type TEXT NOT NULL,
  sensitivity TEXT NOT NULL, data_origin TEXT NOT NULL, project TEXT NOT NULL,
  status TEXT NOT NULL, confidence REAL NOT NULL, importance REAL NOT NULL,
  created_at INTEGER NOT NULL, expires_at INTEGER, source_id TEXT NOT NULL,
  ingested_at INTEGER NOT NULL, derived TEXT NOT NULL, vector BLOB,
  embed_model TEXT NOT NULL DEFAULT '', embed_dim INTEGER NOT NULL DEFAULT 0,
  outcome TEXT NOT NULL DEFAULT '', subpath TEXT NOT NULL DEFAULT '',
  norm_hash TEXT, doc_kind TEXT NOT NULL DEFAULT 'memo'
);
CREATE INDEX IF NOT EXISTS idx_chunks_norm_hash ON chunks(norm_hash);
CREATE INDEX IF NOT EXISTS idx_chunks_scope ON chunks(scope);
CREATE INDEX IF NOT EXISTS idx_chunks_memory_type ON chunks(memory_type);
CREATE INDEX IF NOT EXISTS idx_chunks_status ON chunks(status);
CREATE INDEX IF NOT EXISTS idx_chunks_created_at ON chunks(created_at);
CREATE INDEX IF NOT EXISTS idx_chunks_project ON chunks(project);
CREATE INDEX IF NOT EXISTS idx_chunks_memo_id ON chunks(memo_id);
CREATE INDEX IF NOT EXISTS idx_chunks_outcome ON chunks(outcome);
CREATE INDEX IF NOT EXISTS idx_chunks_subpath ON chunks(subpath);
CREATE INDEX IF NOT EXISTS idx_chunks_source_id ON chunks(source_id);
CREATE TABLE IF NOT EXISTS chunk_entities (
  chunk_id TEXT NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  entity TEXT NOT NULL, PRIMARY KEY(chunk_id, entity)
);
CREATE INDEX IF NOT EXISTS idx_entities_entity ON chunk_entities(entity);
CREATE TABLE IF NOT EXISTS chunk_topics (
  chunk_id TEXT NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  topic TEXT NOT NULL, PRIMARY KEY(chunk_id, topic)
);
CREATE INDEX IF NOT EXISTS idx_topics_topic ON chunk_topics(topic);
CREATE VIRTUAL TABLE IF NOT EXISTS chunks_fts USING fts5(chunk_id UNINDEXED, text);
` + eventSchemaDDL

// dropDDL removes every schema object. The index is a cache over the memo
// files, so an unknown version is rebuilt.
const dropDDL = `
DROP TABLE IF EXISTS event_line_issues;
DROP TABLE IF EXISTS event_files;
DROP TABLE IF EXISTS events;
DROP TABLE IF EXISTS chunks_fts;
DROP TABLE IF EXISTS chunk_topics;
DROP TABLE IF EXISTS chunk_entities;
DROP TABLE IF EXISTS chunks;
DROP TABLE IF EXISTS memos;
`

const (
	// WAL lets readers go on during a write within one process.
	pragmaJournalMode = `PRAGMA journal_mode = WAL`
	// foreign_keys is a PER-CONNECTION pragma and defaults OFF; it MUST be set via
	// the DSN so every (re)opened connection has it ON — otherwise a recycled
	// connection would run deletes with cascades disabled, orphaning chunk rows.
	dsnSuffix = "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"

	// schemaUserVersion is stamped into PRAGMA user_version. An index of any other
	// version, and tables without a version, are dropped and created anew;
	// NeedsReindex then tells the caller to run Reconcile.
	schemaUserVersion = 5

	pragmaUserVersionRead      = `PRAGMA user_version`
	pragmaUserVersionSetPrefix = `PRAGMA user_version = `
	sqlHasMemosTable           = `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'memos'`
)

// Store is the modernc SQLite-backed implementation of MetadataStore and
// VectorStore plus the concrete atomic write/delete/reconcile methods. One
// index.db per memory folder.
type Store struct {
	db *sql.DB
	// folder as the caller wrote it. The index holds paths of memos relative to
	// it, so that they stay right from another working directory, through a link
	// and in a copy of the folder.
	folder       string
	dimensions   int
	needsReindex bool
}

// OpenStore opens (creating if needed) the index.db under folder and brings the
// schema up to date (see prepareSchema). dimensions pins the width of the
// vectors.
func OpenStore(folder string, dimensions int) (*Store, error) {
	path, err := prepareIndexFile(folder)
	if err != nil {
		return nil, wrapStoreError(err, "open index.db")
	}
	// Escaped: a "?" or "#" in the folder's path is part of the name.
	db, err := sql.Open(sqliteDriver, (&url.URL{Scheme: "file", Path: path}).String()+dsnSuffix)
	if err != nil {
		return nil, wrapStoreError(err, "open index.db")
	}
	db.SetMaxOpenConns(maxOpenConns)
	db.SetConnMaxLifetime(0) // don't recycle the single writer connection
	// journal_mode is a persistent DB property (set once); foreign_keys is
	// per-connection and lives in the DSN (see dsnSuffix).
	if _, err := db.Exec(pragmaJournalMode); err != nil {
		_ = db.Close()
		return nil, wrapStoreError(err, "apply pragma")
	}
	needsReindex, err := prepareSchema(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, folder: folder, dimensions: dimensions, needsReindex: needsReindex}, nil
}

// prepareIndexFile creates the index file if there is none and returns its path.
// It holds the text of every memo, so only its owner can read it, and it is not
// written through a link; SQLite gives the files beside it the same permissions.
func prepareIndexFile(folder string) (string, error) {
	abs, err := filepath.Abs(folder)
	if err != nil {
		return "", err
	}
	path := filepath.Join(abs, indexDBFilename)
	for _, side := range []string{"", "-wal", "-shm", "-journal"} {
		if err := ownFile(path + side); err != nil {
			return "", err
		}
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, filePerm)
	if err != nil {
		return "", err
	}
	return path, f.Close()
}

// prepareSchema makes sure that the index has the current schema and returns
// whether the caller must reindex: an index of another version is dropped and
// created anew, since the memo files are the source of truth.
func prepareSchema(db *sql.DB) (bool, error) {
	var userVersion int
	if err := db.QueryRow(pragmaUserVersionRead).Scan(&userVersion); err != nil {
		return false, wrapStoreError(err, "read user_version")
	}
	var memosTables int
	if err := db.QueryRow(sqlHasMemosTable).Scan(&memosTables); err != nil {
		return false, wrapStoreError(err, "probe schema tables")
	}
	// Rebuild when the version differs and there is an index already.
	needsReindex := userVersion != schemaUserVersion && (userVersion != 0 || memosTables > 0)
	// Drop, create and version stamp are one transaction. As separate
	// statements a crash between them would leave a database that looks new on
	// the next open, and NeedsReindex would be lost. In SQLite, DDL and
	// writes of PRAGMA user_version are both transactional.
	tx, err := db.Begin()
	if err != nil {
		return false, wrapStoreError(err, "begin schema")
	}
	defer func() { _ = tx.Rollback() }()
	if needsReindex {
		if _, err := tx.Exec(dropDDL); err != nil {
			return false, wrapStoreError(err, "drop stale schema")
		}
	}
	if _, err := tx.Exec(schemaDDL); err != nil {
		return false, wrapStoreError(err, "create schema")
	}
	if userVersion != schemaUserVersion {
		if _, err := tx.Exec(pragmaUserVersionSetPrefix + strconv.Itoa(schemaUserVersion)); err != nil {
			return false, wrapStoreError(err, "stamp user_version")
		}
	}
	if err := tx.Commit(); err != nil {
		return false, wrapStoreError(err, "commit schema")
	}
	return needsReindex, nil
}

// storedPath is the form in which the index holds the path of a memo.
func (s *Store) storedPath(path string) (string, error) {
	_, rel, err := canonicalEventRel(s.folder, path)
	if err != nil {
		return "", wrapFolderInvalidError(err, path)
	}
	return rel, nil
}

// filePath is the file that a path of the index names. One that leaves the
// folder is not from this program.
func (s *Store) filePath(stored string) (string, error) {
	local := filepath.FromSlash(stored)
	if !filepath.IsLocal(local) {
		return "", wrapStoreError(errFileOutsideCollection, "memo path "+strconv.Quote(stored))
	}
	return filepath.Join(s.folder, local), nil
}

// NeedsReindex reports whether opening the store dropped an incompatible
// previous index (schema-version mismatch). The caller should run Reconcile
// to repopulate from the memo files.
func (s *Store) NeedsReindex() bool { return s.needsReindex }

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// Ping verifies the index database is reachable (health surface).
func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		return wrapStoreError(err, "ping")
	}
	return nil
}

// MemoRecord is the per-memo bookkeeping used by reconcile to diff on-disk files
// against the index.
type MemoRecord struct {
	MemoID string
	Path   string
	Hash   string
	Mtime  int64
}

// MemoIngest bundles one memo's metadata, chunks, and per-chunk vectors for an
// atomic memo-scoped replace. A chunk with NO entry in Vectors is stored with a
// NULL vector and empty embed stamps (pending embedding — the embedder was
// unavailable); EmbedModel/EmbedDim stamp the chunks that DO carry vectors.
type MemoIngest struct {
	MemoID string
	// FormerID is the id this file had when it was indexed last, if that was
	// another one. Its rows go in the same transaction.
	FormerID   string
	Path       string
	Mtime      int64
	MemoHash   string
	Supersedes []string
	Tags       []string
	Chunks     []Chunk
	Vectors    map[string][]float32 // keyed by chunk_id; missing = pending
	EmbedModel string
	EmbedDim   int
}

const (
	sqlSelectMemoChunkIDs = `SELECT chunk_id FROM chunks WHERE memo_id = ?`
	sqlDeleteFTSByChunk   = `DELETE FROM chunks_fts WHERE chunk_id = ?`
	sqlDeleteMemo         = `DELETE FROM memos WHERE memo_id = ?`
	sqlCountMemoOfPath    = `SELECT COUNT(*) FROM memos WHERE memo_id = ? AND path = ?`
	sqlInsertMemo         = `INSERT INTO memos (memo_id, path, mtime, memo_hash, supersedes, tags) VALUES (?,?,?,?,?,?)`
	sqlInsertChunk        = `INSERT INTO chunks (chunk_id, memo_id, seq, heading_path, text, content_hash, source_kind, origin, scope, scope_ref, memory_type, sensitivity, data_origin, project, status, confidence, importance, created_at, expires_at, source_id, ingested_at, derived, vector, embed_model, embed_dim, outcome, subpath, norm_hash, doc_kind) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	sqlInsertEntity       = `INSERT OR IGNORE INTO chunk_entities (chunk_id, entity) VALUES (?, ?)`
	sqlInsertTopic        = `INSERT OR IGNORE INTO chunk_topics (chunk_id, topic) VALUES (?, ?)`
	sqlInsertFTS          = `INSERT INTO chunks_fts (chunk_id, text) VALUES (?, ?)`
)

// IngestMemo atomically REPLACES a memo: it deletes the memo's existing rows
// (chunks/entities/topics cascade; FTS rows deleted explicitly since FTS5 has no
// cascade or UPSERT) then inserts the new memo, chunks, entities, topics, FTS and
// vectors — all in one transaction. This makes re-ingest idempotent and evicts
// stale chunks.
func (s *Store) IngestMemo(ctx context.Context, m *MemoIngest) (err error) {
	stored, err := s.storedPath(m.Path)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapStoreError(err, "begin ingest tx")
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if m.FormerID != "" {
		if _, err = deleteMemoRowsOfPath(ctx, tx, m.FormerID, stored); err != nil {
			return err
		}
	}
	if err = deleteMemoRows(ctx, tx, m.MemoID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, sqlInsertMemo, m.MemoID, stored, m.Mtime, m.MemoHash,
		jsonArray(m.Supersedes), jsonArray(m.Tags)); err != nil {
		return wrapStoreError(err, "insert memo")
	}
	for i := range m.Chunks {
		if err = insertChunk(ctx, tx, m, &m.Chunks[i]); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return wrapStoreError(err, "commit ingest tx")
	}
	return nil
}

// DeleteMemos removes memos (and all their derived rows) atomically. Used by
// reconcile for files that vanished from disk.
func (s *Store) DeleteMemos(ctx context.Context, memoIDs []string) (err error) {
	if len(memoIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapStoreError(err, "begin delete tx")
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	for _, id := range memoIDs {
		if err = deleteMemoRows(ctx, tx, id); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return wrapStoreError(err, "commit delete tx")
	}
	return nil
}

// deleteMemoOfPath removes a memo if the index still holds it for that file,
// and reports whether it did.
func (s *Store) deleteMemoOfPath(ctx context.Context, memoID, path string) (removed bool, err error) {
	stored, err := s.storedPath(path)
	if err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, wrapStoreError(err, "begin delete tx")
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if removed, err = deleteMemoRowsOfPath(ctx, tx, memoID, stored); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, wrapStoreError(err, "commit delete tx")
	}
	return removed, nil
}

// deleteMemoRowsOfPath is deleteMemoRows for a memo that is indexed from that
// file. If another file has the id by now, the rows are that file's and stay.
func deleteMemoRowsOfPath(ctx context.Context, tx *sql.Tx, memoID, stored string) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx, sqlCountMemoOfPath, memoID, stored).Scan(&n); err != nil {
		return false, wrapStoreError(err, "look up memo of path")
	}
	if n == 0 {
		return false, nil
	}
	return true, deleteMemoRows(ctx, tx, memoID)
}

// deleteMemoRows deletes a memo's FTS rows (no cascade) then the memo row (which
// cascades chunks + entities + topics).
func deleteMemoRows(ctx context.Context, tx *sql.Tx, memoID string) error {
	rows, err := tx.QueryContext(ctx, sqlSelectMemoChunkIDs, memoID)
	if err != nil {
		return wrapStoreError(err, "select old chunk ids")
	}
	var oldIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return wrapStoreError(err, "scan old chunk id")
		}
		oldIDs = append(oldIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return wrapStoreError(err, "iterate old chunk ids")
	}
	_ = rows.Close()

	for _, id := range oldIDs {
		if _, err := tx.ExecContext(ctx, sqlDeleteFTSByChunk, id); err != nil {
			return wrapStoreError(err, "delete fts row")
		}
	}
	if _, err := tx.ExecContext(ctx, sqlDeleteMemo, memoID); err != nil {
		return wrapStoreError(err, "delete memo row")
	}
	return nil
}

func insertChunk(ctx context.Context, tx *sql.Tx, m *MemoIngest, c *Chunk) error {
	return insertChunkRow(ctx, tx, m.Vectors, m.EmbedModel, m.EmbedDim, c)
}

// insertChunkRow writes one chunk (+ entities, topics, FTS row) — shared by the
// memo and event write paths. Event chunks carry no dedup fingerprint (the
// exact-tier dedup is a memo concern; a memo quoting an event is not a
// duplicate memo), and an empty (metadata-only) text gets no FTS row.
func insertChunkRow(ctx context.Context, tx *sql.Tx, vectors map[string][]float32, model string, dim int, c *Chunk) error {
	fm := c.Frontmatter
	docKind := c.DocKind
	if docKind == "" {
		docKind = DocKindMemo
	}
	// A missing vector is stored as NULL with empty embed stamps: the chunk is
	// pending embedding (lexical retrieval works; BackfillEmbeddings heals it).
	var vectorArg any
	embedModel, embedDim := "", 0
	if vec, ok := vectors[c.ID]; ok && vec != nil {
		vectorArg = encodeVector(vec)
		embedModel, embedDim = model, dim
	}
	// norm_hash is the dedup fingerprint; NULL for texts too short to
	// fingerprint meaningfully (a short chunk equal to another short chunk is
	// noise, not a duplicate signal).
	var normHashArg any
	if h, ok := dedupNormHash(c.Text); ok && docKind == DocKindMemo {
		normHashArg = h
	}
	if _, err := tx.ExecContext(ctx, sqlInsertChunk,
		c.ID, c.MemoID, c.Seq, jsonArray(c.HeadingPath), c.Text, c.ContentHash,
		string(fm.SourceKind), fm.Origin, string(fm.Scope), fm.ScopeRef, string(fm.MemoryType),
		string(fm.Sensitivity), fm.DataOrigin, fm.Project, string(fm.Status), fm.Confidence,
		fm.Importance, fm.CreatedAt.Unix(), expiresAtUnix(fm.ExpiresAt), fm.SourceID,
		fm.IngestedAt.Unix(), jsonMap(fm.Derived), vectorArg, embedModel, embedDim,
		fm.Outcome, c.Subpath, normHashArg, string(docKind),
	); err != nil {
		return wrapStoreError(err, "insert chunk")
	}
	for _, entity := range fm.Entities {
		if _, err := tx.ExecContext(ctx, sqlInsertEntity, c.ID, entity); err != nil {
			return wrapStoreError(err, "insert entity")
		}
	}
	for _, topic := range fm.Topics {
		if _, err := tx.ExecContext(ctx, sqlInsertTopic, c.ID, topic); err != nil {
			return wrapStoreError(err, "insert topic")
		}
	}
	if c.Text == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, sqlInsertFTS, c.ID, c.Text); err != nil {
		return wrapStoreError(err, "insert fts")
	}
	return nil
}

const (
	// Memo bookkeeping is memo-kind only: event documents also own memos rows
	// (FK anchor for their chunks) but are diffed per FILE via event_files.
	sqlSelectAllMemos   = `SELECT memo_id, path, memo_hash, mtime FROM memos WHERE doc_kind = 'memo'`
	sqlSelectMemoByPath = sqlSelectAllMemos + ` AND path = ?`
)

// KnownMemo returns the record of the memo at path (ok=false when it is not
// indexed). IngestFile uses it so as not to load the whole table per call.
func (s *Store) KnownMemo(ctx context.Context, path string) (MemoRecord, bool, error) {
	var r MemoRecord
	stored, err := s.storedPath(path)
	if err != nil {
		return r, false, err
	}
	err = s.db.QueryRowContext(ctx, sqlSelectMemoByPath, stored).
		Scan(&r.MemoID, &r.Path, &r.Hash, &r.Mtime)
	if err == sql.ErrNoRows {
		return MemoRecord{}, false, nil
	}
	if err != nil {
		return MemoRecord{}, false, wrapStoreError(err, "select memo by path")
	}
	r.Path = path
	return r, true, nil
}

func (s *Store) KnownMemos(ctx context.Context) (map[string]MemoRecord, error) {
	rows, err := s.db.QueryContext(ctx, sqlSelectAllMemos)
	if err != nil {
		return nil, wrapStoreError(err, "select memos")
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]MemoRecord)
	for rows.Next() {
		var r MemoRecord
		if err := rows.Scan(&r.MemoID, &r.Path, &r.Hash, &r.Mtime); err != nil {
			return nil, wrapStoreError(err, "scan memo")
		}
		if r.Path, err = s.filePath(r.Path); err != nil {
			return nil, err
		}
		out[r.Path] = r
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStoreError(err, "iterate memos")
	}
	return out, nil
}

// ---- filtering ----

// buildFilterWhere builds a parameterized WHERE clause from a Filter. Without
// an explicit filter: status active, not expired, memos only.
//
// Memo clauses stand as they are when only memos are in scope, are guarded as
// `(doc_kind <> 'memo' OR …)` when events are in scope too, and are dropped when
// only events are. Event clauses mirror that.
func buildFilterWhere(f Filter, now int64) (string, []any) {
	var clauses []string
	var args []any
	memoIn, eventIn := resolveDocKinds(f.DocKinds)

	if len(f.Statuses) > 0 {
		clauses, args = appendInClause(clauses, args, colStatus, statusStrings(f.Statuses))
	} else {
		clauses = append(clauses, colStatus+" = ?")
		args = append(args, string(MemoStatusActive))
	}
	if !f.IncludeExpired {
		clauses = append(clauses, "(expires_at IS NULL OR expires_at > ?)")
		args = append(args, now)
	}
	clauses, args = appendDocKindClause(clauses, args, memoIn, eventIn)
	if f.SubpathPrefix != "" {
		// The prefix is one of path segments: "work" matches itself and
		// everything under it, never "work-archive". Wildcards of LIKE in
		// it are escaped: a folder "proj_alpha" must not match "projXalpha/…".
		clauses = append(clauses, "("+colSubpath+" = ? OR "+colSubpath+" LIKE ? ESCAPE '"+likeEscapeChar+"')")
		args = append(args, f.SubpathPrefix, escapeLike(f.SubpathPrefix)+subpathSubtreeSuffix)
	}
	if f.CreatedAfter != nil {
		clauses = append(clauses, colCreatedAt+" >= ?")
		args = append(args, f.CreatedAfter.Unix())
	}
	if f.CreatedBefore != nil {
		clauses = append(clauses, colCreatedAt+" <= ?")
		args = append(args, f.CreatedBefore.Unix())
	}
	if memoIn {
		memoClauses, memoArgs := buildMemoClauses(f)
		clauses, args = appendKindScoped(clauses, args, memoClauses, memoArgs, DocKindMemo, eventIn)
	}
	if eventIn {
		if c, a := buildEventClause(f.Event); c != "" {
			clauses, args = appendKindScoped(clauses, args, []string{c}, a, DocKindEvent, memoIn)
		}
	}

	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// buildMemoClauses emits the constraints that apply to memos.
func buildMemoClauses(f Filter) ([]string, []any) {
	var clauses []string
	var args []any
	if len(f.Scopes) > 0 {
		clauses, args = appendInClause(clauses, args, colScope, scopeStrings(f.Scopes))
	}
	if f.ScopeRef != "" {
		clauses = append(clauses, colScopeRef+" = ?")
		args = append(args, f.ScopeRef)
	}
	if len(f.MemoryTypes) > 0 {
		clauses, args = appendInClause(clauses, args, colMemoryType, memoryTypeStrings(f.MemoryTypes))
	}
	if len(f.Sensitivities) > 0 {
		clauses, args = appendInClause(clauses, args, colSensitivity, sensitivityStrings(f.Sensitivities))
	}
	if f.DataOrigin != "" {
		clauses = append(clauses, colDataOrigin+" = ?")
		args = append(args, f.DataOrigin)
	}
	if f.Project != "" {
		clauses = append(clauses, colProject+" = ?")
		args = append(args, f.Project)
	}
	if len(f.Outcomes) > 0 {
		clauses, args = appendInClause(clauses, args, colOutcome, f.Outcomes)
	}
	if len(f.Origins) > 0 {
		clauses, args = appendInClause(clauses, args, colOrigin, f.Origins)
	}
	if f.MinConfidence != nil {
		clauses = append(clauses, colConfidence+" >= ?")
		args = append(args, *f.MinConfidence)
	}
	if f.MinImportance != nil {
		clauses = append(clauses, colImportance+" >= ?")
		args = append(args, *f.MinImportance)
	}
	if len(f.EntitiesAny) > 0 {
		clauses, args = appendChildSubquery(clauses, args, subqEntities, f.EntitiesAny)
	}
	if len(f.TopicsAny) > 0 {
		clauses, args = appendChildSubquery(clauses, args, subqTopics, f.TopicsAny)
	}
	return clauses, args
}

const (
	colStatus      = "status"
	colScope       = "scope"
	colScopeRef    = "scope_ref"
	colMemoryType  = "memory_type"
	colSensitivity = "sensitivity"
	colDataOrigin  = "data_origin"
	colProject     = "project"
	colOrigin      = "origin"
	colCreatedAt   = "created_at"
	colConfidence  = "confidence"
	colImportance  = "importance"
	colOutcome     = "outcome"
	colSubpath     = "subpath"

	subqEntities = "chunk_id IN (SELECT chunk_id FROM chunk_entities WHERE entity IN (%s))"
	subqTopics   = "chunk_id IN (SELECT chunk_id FROM chunk_topics WHERE topic IN (%s))"
)

func appendInClause(clauses []string, args []any, col string, values []string) ([]string, []any) {
	placeholders := make([]string, len(values))
	for i, v := range values {
		placeholders[i] = "?"
		args = append(args, v)
	}
	clauses = append(clauses, col+" IN ("+strings.Join(placeholders, ",")+")")
	return clauses, args
}

func appendChildSubquery(clauses []string, args []any, tmpl string, values []string) ([]string, []any) {
	placeholders := make([]string, len(values))
	for i, v := range values {
		placeholders[i] = "?"
		args = append(args, v)
	}
	clauses = append(clauses, strings.Replace(tmpl, "%s", strings.Join(placeholders, ","), 1))
	return clauses, args
}

const sqlCandidatesPrefix = `SELECT chunk_id FROM chunks`

// Candidates resolves a filter to matching chunk IDs.
func (s *Store) Candidates(ctx context.Context, f Filter) ([]string, error) {
	if err := f.check(); err != nil {
		return nil, err
	}
	where, args := buildFilterWhere(f, time.Now().Unix())
	rows, err := s.db.QueryContext(ctx, sqlCandidatesPrefix+where, args...)
	if err != nil {
		return nil, wrapStoreError(err, "candidates query")
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrapStoreError(err, "scan candidate")
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStoreError(err, "iterate candidates")
	}
	return ids, nil
}

// List returns full chunks by filter + sort + limit (no scoring).
func (s *Store) List(ctx context.Context, req ListRequest) ([]Chunk, error) {
	if err := req.Filter.check(); err != nil {
		return nil, err
	}
	where, args := buildFilterWhere(req.Filter, time.Now().Unix())
	query := sqlSelectChunkCols + where + orderByClause(req.SortBy, req.Desc)
	if req.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, req.Limit)
		if req.Offset > 0 {
			query += " OFFSET ?"
			args = append(args, req.Offset)
		}
	} else if req.Offset > 0 {
		// SQLite requires LIMIT before OFFSET; -1 means "no limit".
		query += " LIMIT -1 OFFSET ?"
		args = append(args, req.Offset)
	}
	return s.queryChunks(ctx, query, args)
}

func orderByClause(sortBy SortField, desc bool) string {
	col := colCreatedAt
	switch sortBy {
	case SortByImportance:
		col = colImportance
	case SortByConfidence:
		col = colConfidence
	}
	dir := " ASC"
	if desc {
		dir = " DESC"
	}
	return " ORDER BY " + col + dir
}

// ---- lexical (FTS5 / bm25) ----

const sqlLexical = `SELECT chunk_id, bm25(chunks_fts) FROM chunks_fts WHERE chunks_fts MATCH ? AND chunk_id IN (%s) ORDER BY 2 ASC LIMIT ?`

// Lexical runs FTS5 BM25 over the filtered candidate set. bm25() is negative
// (more relevant = more negative); LexicalScore is negated so higher = better,
// consistent with the semantic score sign for fusion/display. topK <= 0 means
// unlimited (SQLite LIMIT -1), matching the semantic leg — LIMIT 0 would
// silently return nothing and strip hybrid of its whole lexical leg.
func (s *Store) Lexical(ctx context.Context, query string, f Filter, topK int) ([]ScoredChunk, error) {
	candidates, err := s.Candidates(ctx, f)
	if err != nil {
		return nil, err
	}
	ftsQuery := sanitizeFTSQuery(query)
	if len(candidates) == 0 || ftsQuery == "" {
		return nil, nil
	}
	limit := topK
	if limit <= 0 {
		limit = sqlNoLimit
	}
	scores := make(map[string]float64)
	for _, batch := range batchStrings(candidates, inClauseBatch) {
		placeholders := repeatPlaceholders(len(batch))
		stmt := strings.Replace(sqlLexical, "%s", placeholders, 1)
		args := make([]any, 0, len(batch)+2)
		args = append(args, ftsQuery)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, limit)
		if err := s.collectLexical(ctx, stmt, args, scores); err != nil {
			return nil, err
		}
	}
	ids := topScoreIDs(scores, topK)
	return s.chunksToScored(ctx, ids, scores, scoreKindLexical)
}

// sqlNoLimit is SQLite's "no LIMIT" sentinel for a parameterized LIMIT clause.
const sqlNoLimit = -1

func (s *Store) collectLexical(ctx context.Context, stmt string, args []any, scores map[string]float64) error {
	rows, err := s.db.QueryContext(ctx, stmt, args...)
	if err != nil {
		return wrapStoreError(err, "lexical query")
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var bm25 float64
		if err := rows.Scan(&id, &bm25); err != nil {
			return wrapStoreError(err, "scan lexical")
		}
		scores[id] = -bm25 // negate: higher = more relevant
	}
	return rows.Err()
}

// sanitizeFTSQuery turns free-text into a safe FTS5 OR-query: each alphanumeric
// token becomes a quoted single-term phrase and the terms are OR-joined, so
// documents matching ANY term are ranked by bm25. Quoting each token neutralizes
// FTS5 operators/punctuation in user input. Returns "" if there are no tokens.
func sanitizeFTSQuery(query string) string {
	tokens := strings.FieldsFunc(query, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	quoted := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		quoted = append(quoted, `"`+tok+`"`)
	}
	return strings.Join(quoted, " OR ")
}

// likeEscapeChar / escapeLike — SQL LIKE wildcard hygiene for the subpath
// subtree leg. Backslash doubles first so escaped input stays unambiguous.
const (
	likeEscapeChar       = `\`
	subpathSubtreeSuffix = "/%"
)

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, likeEscapeChar, likeEscapeChar+likeEscapeChar)
	s = strings.ReplaceAll(s, "%", likeEscapeChar+"%")
	s = strings.ReplaceAll(s, "_", likeEscapeChar+"_")
	return s
}
