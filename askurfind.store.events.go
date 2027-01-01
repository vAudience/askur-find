// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// Storage of event documents. An event uses the tables of the memos: one memos
// row (doc_kind 'event', the foreign-key anchor) and its chunks, so that
// filters and all query modes work unchanged, and one `events` row for the
// provenance. The incremental state of each file is in event_files (offset and
// sha256 of exactly the indexed prefix); malformed lines are kept in
// event_line_issues, so that they can be listed after the run that found them.
const eventSchemaDDL = `
CREATE INDEX IF NOT EXISTS idx_chunks_doc_kind ON chunks(doc_kind);
CREATE TABLE IF NOT EXISTS events (
  event_id TEXT PRIMARY KEY REFERENCES memos(memo_id) ON DELETE CASCADE,
  segment_id TEXT NOT NULL, line INTEGER NOT NULL, byte_offset INTEGER NOT NULL,
  line_sha256 TEXT NOT NULL, ts TEXT NOT NULL, ts_nano INTEGER NOT NULL,
  kind TEXT NOT NULL, role TEXT NOT NULL, source TEXT NOT NULL, channel TEXT NOT NULL,
  sender_ref TEXT NOT NULL, trust_tier TEXT NOT NULL,
  untrusted_in INTEGER NOT NULL, sensitive_in INTEGER NOT NULL, taint_origin TEXT NOT NULL,
  thread_id TEXT NOT NULL, session_id TEXT NOT NULL, parent_id TEXT NOT NULL,
  because TEXT NOT NULL, supersedes TEXT NOT NULL, metadata_only INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_events_segment ON events(segment_id);
CREATE INDEX IF NOT EXISTS idx_events_kind ON events(kind);
CREATE INDEX IF NOT EXISTS idx_events_channel ON events(channel);
CREATE INDEX IF NOT EXISTS idx_events_sender ON events(sender_ref);
CREATE INDEX IF NOT EXISTS idx_events_tier ON events(trust_tier);
CREATE INDEX IF NOT EXISTS idx_events_thread ON events(thread_id);
CREATE INDEX IF NOT EXISTS idx_events_session ON events(session_id);
CREATE INDEX IF NOT EXISTS idx_events_ts ON events(ts_nano);
CREATE TABLE IF NOT EXISTS event_files (
  segment_id TEXT PRIMARY KEY, path TEXT NOT NULL, byte_offset INTEGER NOT NULL,
  prefix_sha256 TEXT NOT NULL, lines INTEGER NOT NULL, events INTEGER NOT NULL,
  issues INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS event_line_issues (
  segment_id TEXT NOT NULL REFERENCES event_files(segment_id) ON DELETE CASCADE,
  line INTEGER NOT NULL, byte_offset INTEGER NOT NULL, event_id TEXT NOT NULL,
  field TEXT NOT NULL, detail TEXT NOT NULL, severity TEXT NOT NULL,
  PRIMARY KEY (segment_id, line, severity)
);
`

// ---- filter SQL ----

const (
	colDocKind         = "doc_kind"
	sqlEventSubqPrefix = "memo_id IN (SELECT event_id FROM events WHERE "
	sqlBoolTrue        = 1
	sqlBoolFalse       = 0
)

// resolveDocKinds says which kinds are in scope; empty = memos only.
func resolveDocKinds(kinds []DocKind) (memoIn, eventIn bool) {
	if len(kinds) == 0 {
		return true, false
	}
	for _, k := range kinds {
		switch k {
		case DocKindMemo:
			memoIn = true
		case DocKindEvent:
			eventIn = true
		}
	}
	return memoIn, eventIn
}

// appendDocKindClause restricts rows to the requested kinds (no clause when
// both are in scope; an all-unknown request matches nothing).
func appendDocKindClause(clauses []string, args []any, memoIn, eventIn bool) ([]string, []any) {
	switch {
	case memoIn && eventIn:
		return clauses, args
	case memoIn:
		return append(clauses, colDocKind+" = ?"), append(args, string(DocKindMemo))
	case eventIn:
		return append(clauses, colDocKind+" = ?"), append(args, string(DocKindEvent))
	default:
		return append(clauses, "0"), args
	}
}

// appendKindScoped adds one kind's constraints. When the other kind is also in
// scope the constraints are guarded so they never filter the other kind:
// `(doc_kind <> kind OR (…))`.
func appendKindScoped(clauses []string, args []any, kindClauses []string, kindArgs []any, kind DocKind, otherIn bool) ([]string, []any) {
	if len(kindClauses) == 0 {
		return clauses, args
	}
	joined := strings.Join(kindClauses, " AND ")
	if !otherIn {
		return append(clauses, joined), append(args, kindArgs...)
	}
	clauses = append(clauses, "("+colDocKind+" <> ? OR ("+joined+"))")
	args = append(args, string(kind))
	return clauses, append(args, kindArgs...)
}

// buildEventClause compiles an EventFilter into ONE subquery over the events
// table ("" when the filter is empty).
func buildEventClause(f EventFilter) (string, []any) {
	if f.IsZero() {
		return "", nil
	}
	var c []string
	var a []any
	c, a = appendInIfAny(c, a, "kind", enumStrings(f.Kinds))
	c, a = appendInIfAny(c, a, "role", enumStrings(f.Roles))
	c, a = appendInIfAny(c, a, "channel", f.Channels)
	if f.SourcePrefix != "" {
		c = append(c, "source LIKE ? ESCAPE '"+likeEscapeChar+"'")
		a = append(a, escapeLike(f.SourcePrefix)+likeContainsWildcard)
	}
	c, a = appendInIfAny(c, a, "sender_ref", f.SenderRefs)
	c, a = appendInIfAny(c, a, "trust_tier", enumStrings(f.TrustTiers))
	if len(f.ExcludeTrustTiers) > 0 {
		excl := enumStrings(f.ExcludeTrustTiers)
		c = append(c, "trust_tier NOT IN ("+repeatPlaceholders(len(excl))+")")
		for _, v := range excl {
			a = append(a, v)
		}
	}
	if f.UntrustedIn != nil {
		c = append(c, "untrusted_in = ?")
		a = append(a, sqlBool(*f.UntrustedIn))
	}
	if f.SensitiveIn != nil {
		c = append(c, "sensitive_in = ?")
		a = append(a, sqlBool(*f.SensitiveIn))
	}
	c, a = appendInIfAny(c, a, "thread_id", f.ThreadIDs)
	c, a = appendInIfAny(c, a, "session_id", f.SessionIDs)
	c, a = appendInIfAny(c, a, "segment_id", f.Segments)
	if f.TSFrom != nil {
		c = append(c, "ts_nano >= ?")
		a = append(a, f.TSFrom.UnixNano())
	}
	if f.TSTo != nil {
		c = append(c, "ts_nano <= ?")
		a = append(a, f.TSTo.UnixNano())
	}
	return sqlEventSubqPrefix + strings.Join(c, " AND ") + ")", a
}

// appendInIfAny adds `col IN (…)` only for a non-empty value list (an empty
// list means "no constraint", never "match nothing").
func appendInIfAny(clauses []string, args []any, col string, values []string) ([]string, []any) {
	if len(values) == 0 {
		return clauses, args
	}
	return appendInClause(clauses, args, col, values)
}

func sqlBool(v bool) int {
	if v {
		return sqlBoolTrue
	}
	return sqlBoolFalse
}

// enumStrings converts a typed-string slice for IN-clause args.
func enumStrings[T ~string](v []T) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = string(x)
	}
	return out
}

// ---- incremental file state ----

const (
	sqlSelectEventFileCols = `SELECT segment_id, path, byte_offset, prefix_sha256, lines, events, issues, updated_at FROM event_files`
	sqlSelectEventFile     = sqlSelectEventFileCols + ` WHERE segment_id = ?`
	sqlSelectEventFiles    = sqlSelectEventFileCols + ` ORDER BY segment_id`
	sqlSelectEventIssues   = `SELECT i.segment_id, f.path, i.line, i.byte_offset, i.event_id, i.field, i.detail, i.severity FROM event_line_issues i JOIN event_files f ON f.segment_id = i.segment_id WHERE i.segment_id = ? ORDER BY i.line, i.severity`

	// The upsert only advances a row still at the offset+hash this run started
	// from: a concurrent writer (single-writer rule violated) makes it affect
	// zero rows instead of silently interleaving two runs.
	sqlUpsertEventFile = `INSERT INTO event_files (segment_id, path, byte_offset, prefix_sha256, lines, events, issues, updated_at)
VALUES (?,?,?,?,?,?,?,?)
ON CONFLICT(segment_id) DO UPDATE SET path = excluded.path, byte_offset = excluded.byte_offset,
  prefix_sha256 = excluded.prefix_sha256, lines = excluded.lines, events = events + excluded.events,
  issues = issues + excluded.issues, updated_at = excluded.updated_at
WHERE event_files.byte_offset = ? AND event_files.prefix_sha256 = ?`
	sqlInsertEventIssue = `INSERT OR REPLACE INTO event_line_issues (segment_id, line, byte_offset, event_id, field, detail, severity) VALUES (?,?,?,?,?,?,?)`
	sqlInsertEventMemo  = `INSERT INTO memos (memo_id, path, mtime, memo_hash, supersedes, tags, doc_kind) VALUES (?,?,?,?,'[]','[]','event')`
	sqlInsertEvent      = `INSERT INTO events (event_id, segment_id, line, byte_offset, line_sha256, ts, ts_nano, kind, role, source, channel, sender_ref, trust_tier, untrusted_in, sensitive_in, taint_origin, thread_id, session_id, parent_id, because, supersedes, metadata_only) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	sqlEventIDOwner     = `SELECT m.doc_kind, COALESCE(e.segment_id, ''), COALESCE(e.line, 0) FROM memos m LEFT JOIN events e ON e.event_id = m.memo_id WHERE m.memo_id = ?`
)

// eventFileState returns the persisted state of one segment (ok=false when
// the segment was never indexed).
func (s *Store) eventFileState(ctx context.Context, segment string) (EventSegmentState, bool, error) {
	row := s.db.QueryRowContext(ctx, sqlSelectEventFile, segment)
	st, err := scanEventFileState(row.Scan)
	if err == sql.ErrNoRows {
		return EventSegmentState{}, false, nil
	}
	if err != nil {
		return EventSegmentState{}, false, wrapStoreError(err, "select event file state")
	}
	return st, true, nil
}

// eventFileStates lists every segment's state (issues hydrated on request).
func (s *Store) eventFileStates(ctx context.Context, withIssues bool) ([]EventSegmentState, error) {
	rows, err := s.db.QueryContext(ctx, sqlSelectEventFiles)
	if err != nil {
		return nil, wrapStoreError(err, "select event file states")
	}
	var out []EventSegmentState
	for rows.Next() {
		st, err := scanEventFileState(rows.Scan)
		if err != nil {
			_ = rows.Close()
			return nil, wrapStoreError(err, "scan event file state")
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, wrapStoreError(err, "iterate event file states")
	}
	_ = rows.Close()
	if withIssues {
		for i := range out {
			if out[i].Issues, err = s.eventLineIssues(ctx, out[i].Segment); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func scanEventFileState(scan func(dest ...any) error) (EventSegmentState, error) {
	var st EventSegmentState
	var updated int64
	err := scan(&st.Segment, &st.Path, &st.ByteOffset, &st.PrefixSHA256, &st.Lines, &st.Events, &st.IssueCount, &updated)
	st.UpdatedAt = time.Unix(updated, 0).UTC()
	return st, err
}

// eventLineIssues returns the persisted issues of one segment, in line order.
func (s *Store) eventLineIssues(ctx context.Context, segment string) ([]EventLineIssue, error) {
	rows, err := s.db.QueryContext(ctx, sqlSelectEventIssues, segment)
	if err != nil {
		return nil, wrapStoreError(err, "select event issues")
	}
	defer func() { _ = rows.Close() }()
	var out []EventLineIssue
	for rows.Next() {
		var iss EventLineIssue
		if err := rows.Scan(&iss.Segment, &iss.Path, &iss.Line, &iss.ByteOffset, &iss.EventID, &iss.Field, &iss.Detail, &iss.Severity); err != nil {
			return nil, wrapStoreError(err, "scan event issue")
		}
		out = append(out, iss)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStoreError(err, "iterate event issues")
	}
	return out, nil
}

// eventIDOwner reports where an id is already indexed: ok=false when it is
// free; otherwise the owning kind and, for events, segment + line.
func (s *Store) eventIDOwner(ctx context.Context, id string) (kind DocKind, segment string, line int, ok bool, err error) {
	var k string
	err = s.db.QueryRowContext(ctx, sqlEventIDOwner, id).Scan(&k, &segment, &line)
	if err == sql.ErrNoRows {
		return "", "", 0, false, nil
	}
	if err != nil {
		return "", "", 0, false, wrapStoreError(err, "event id lookup")
	}
	return DocKind(k), segment, line, true, nil
}

// eventDoc is one parsed event ready to store: provenance + its chunks.
type eventDoc struct {
	meta   EventMeta
	chunks []Chunk
}

// eventWindow is one atomic unit of incremental ingest: the documents and
// issues of a run of consecutive complete lines, plus the file state AFTER
// them. Committing it is all-or-nothing, so the stored offset never runs
// ahead of (or behind) the stored rows.
type eventWindow struct {
	segment, path string
	mtime         int64
	prevOffset    int64
	prevSHA256    string
	offset        int64
	prefixSHA256  string
	lines         int
	docs          []eventDoc
	issues        []EventLineIssue // both severities
	errorIssues   int
	vectors       map[string][]float32 // keyed by chunk id; missing = pending
}

// commitEventWindow writes one window in a single transaction.
func (s *Store) commitEventWindow(ctx context.Context, w *eventWindow, model string, dim int) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapStoreError(err, "begin event window tx")
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	res, err := tx.ExecContext(ctx, sqlUpsertEventFile, w.segment, w.path, w.offset, w.prefixSHA256,
		w.lines, len(w.docs), w.errorIssues, time.Now().Unix(), w.prevOffset, w.prevSHA256)
	if err != nil {
		return wrapStoreError(err, "upsert event file state")
	}
	if n, rerr := res.RowsAffected(); rerr != nil || n != 1 {
		return newSegmentPrefixChangedError(w.path, w.segment, errDetailConcurrentWriter)
	}
	for _, iss := range w.issues {
		if _, err = tx.ExecContext(ctx, sqlInsertEventIssue, w.segment, iss.Line, iss.ByteOffset,
			iss.EventID, iss.Field, iss.Detail, iss.Severity); err != nil {
			return wrapStoreError(err, "insert event issue")
		}
	}
	for i := range w.docs {
		if err = insertEventDoc(ctx, tx, w, &w.docs[i], model, dim); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return wrapStoreError(err, "commit event window tx")
	}
	return nil
}

// errDetailConcurrentWriter explains a lost optimistic-concurrency race on the
// file state (a second writer advanced it — the single-writer rule).
const errDetailConcurrentWriter = "event file state changed during ingest (concurrent writer?)"

func insertEventDoc(ctx context.Context, tx *sql.Tx, w *eventWindow, d *eventDoc, model string, dim int) error {
	m := &d.meta
	if _, err := tx.ExecContext(ctx, sqlInsertEventMemo, m.ID, w.path, w.mtime, m.LineSHA256); err != nil {
		return wrapStoreError(err, "insert event memo row")
	}
	if _, err := tx.ExecContext(ctx, sqlInsertEvent, m.ID, m.Segment, m.Line, m.ByteOffset, m.LineSHA256,
		m.TS.Format(time.RFC3339Nano), m.TS.UnixNano(), string(m.Kind), string(m.Role), m.Source, m.Channel,
		m.SenderRef, string(m.TrustTier), sqlBool(m.Taint.UntrustedIn), sqlBool(m.Taint.SensitiveIn),
		jsonArray(m.Taint.Origin), m.ThreadID, m.SessionID, m.ParentID, jsonArray(m.Because), m.Supersedes,
		sqlBool(m.MetadataOnly)); err != nil {
		return wrapStoreError(err, "insert event row")
	}
	for i := range d.chunks {
		if err := insertChunkRow(ctx, tx, w.vectors, model, dim, &d.chunks[i]); err != nil {
			return err
		}
	}
	return nil
}

// ---- segment lifecycle ----

const (
	sqlSegmentExists       = `SELECT (SELECT COUNT(*) FROM event_files WHERE segment_id = ?) + (SELECT COUNT(*) FROM events WHERE segment_id = ?)`
	sqlDeleteSegmentFTS    = `DELETE FROM chunks_fts WHERE chunk_id IN (SELECT c.chunk_id FROM chunks c JOIN events e ON e.event_id = c.memo_id WHERE e.segment_id = ?)`
	sqlDeleteSegmentMemos  = `DELETE FROM memos WHERE memo_id IN (SELECT event_id FROM events WHERE segment_id = ?)`
	sqlDeleteSegmentState  = `DELETE FROM event_files WHERE segment_id = ?`
	sqlCompactFTS          = `INSERT INTO chunks_fts(chunks_fts) VALUES('optimize')`
	sqlVacuum              = `VACUUM`
	sqlWALCheckpointTrunc  = `PRAGMA wal_checkpoint(TRUNCATE)`
	sqlSelectEventMetaCols = `SELECT event_id, segment_id, line, byte_offset, line_sha256, ts, kind, role, source, channel, sender_ref, trust_tier, untrusted_in, sensitive_in, taint_origin, thread_id, session_id, parent_id, because, supersedes, metadata_only FROM events WHERE event_id IN (%s)`
)

// deleteEventSegments removes every document of the given segments (FTS rows
// explicitly — no cascade — then the memos rows, which cascade chunks, child
// terms and events) plus their file state and recorded issues, in one
// transaction. Unknown segments are no-ops. Returns how many existed.
func (s *Store) deleteEventSegments(ctx context.Context, segments []string) (n int, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, wrapStoreError(err, "begin segment delete tx")
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	for _, seg := range segments {
		var present int
		if err = tx.QueryRowContext(ctx, sqlSegmentExists, seg, seg).Scan(&present); err != nil {
			return 0, wrapStoreError(err, "probe segment")
		}
		if present == 0 {
			continue
		}
		for _, stmt := range []string{sqlDeleteSegmentFTS, sqlDeleteSegmentMemos, sqlDeleteSegmentState} {
			if _, err = tx.ExecContext(ctx, stmt, seg); err != nil {
				return 0, wrapStoreError(err, "delete segment rows")
			}
		}
		n++
	}
	if err = tx.Commit(); err != nil {
		return 0, wrapStoreError(err, "commit segment delete tx")
	}
	return n, nil
}

// compact rewrites the index so deleted rows stop occupying live pages: FTS5
// segment merge (drops deleted-token entries), VACUUM (rebuilds the file
// without free pages), WAL checkpoint+truncate (empties the sidecar).
func (s *Store) compact(ctx context.Context) error {
	for _, stmt := range []string{sqlCompactFTS, sqlVacuum, sqlWALCheckpointTrunc} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return wrapStoreError(err, "compact index")
		}
	}
	return nil
}

// ---- hit hydration ----

// hydrateEvents attaches EventMeta to every event chunk (batched by id).
func (s *Store) hydrateEvents(ctx context.Context, chunks []Chunk) error {
	var ids []string
	seen := map[string]bool{}
	for i := range chunks {
		if chunks[i].DocKind == DocKindEvent && !seen[chunks[i].MemoID] {
			seen[chunks[i].MemoID] = true
			ids = append(ids, chunks[i].MemoID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	metas := make(map[string]*EventMeta, len(ids))
	for _, batch := range batchStrings(ids, inClauseBatch) {
		if err := s.loadEventMetas(ctx, batch, metas); err != nil {
			return err
		}
	}
	for i := range chunks {
		if m, ok := metas[chunks[i].MemoID]; ok && chunks[i].DocKind == DocKindEvent {
			cp := *m
			chunks[i].Event = &cp
		}
	}
	return nil
}

func (s *Store) loadEventMetas(ctx context.Context, batch []string, out map[string]*EventMeta) error {
	stmt := strings.Replace(sqlSelectEventMetaCols, "%s", repeatPlaceholders(len(batch)), 1)
	args := make([]any, len(batch))
	for i, id := range batch {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, stmt, args...)
	if err != nil {
		return wrapStoreError(err, "select event metas")
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			m                              EventMeta
			ts, kind, role, tier           string
			untrusted, sensitive, metaOnly int
			origin, because                string
		)
		if err := rows.Scan(&m.ID, &m.Segment, &m.Line, &m.ByteOffset, &m.LineSHA256, &ts, &kind, &role,
			&m.Source, &m.Channel, &m.SenderRef, &tier, &untrusted, &sensitive, &origin, &m.ThreadID,
			&m.SessionID, &m.ParentID, &because, &m.Supersedes, &metaOnly); err != nil {
			return wrapStoreError(err, "scan event meta")
		}
		m.TS, _ = time.Parse(time.RFC3339Nano, ts) // written by us in this exact format
		m.Kind, m.Role, m.TrustTier = EventKind(kind), EventRole(role), TrustTier(tier)
		m.Taint = EventTaint{UntrustedIn: untrusted == sqlBoolTrue, SensitiveIn: sensitive == sqlBoolTrue, Origin: parseJSONArray(origin)}
		m.Because = parseJSONArray(because)
		m.MetadataOnly = metaOnly == sqlBoolTrue
		out[m.ID] = &m
	}
	if err := rows.Err(); err != nil {
		return wrapStoreError(err, "iterate event metas")
	}
	return nil
}
