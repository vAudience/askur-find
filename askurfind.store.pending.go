// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"sort"
	"strconv"
	"strings"
)

// Pending embeddings, statistics per sub-directory, and the paths of memos.
// Backfill, health and statistics share one predicate, so that they agree: an
// active chunk is pending when it has no vector, or one of another model or
// dimension than the config pins. Chunks without text (metadata-only events) are
// never pending.
const (
	sqlPendingPredicate    = `status = ? AND text <> '' AND (vector IS NULL OR embed_model != ? OR embed_dim != ?)`
	sqlSelectPendingChunks = `SELECT chunk_id, text FROM chunks WHERE ` + sqlPendingPredicate + ` ORDER BY chunk_id LIMIT ?`
	sqlCountPendingChunks  = `SELECT COUNT(*) FROM chunks WHERE ` + sqlPendingPredicate
	sqlUpdateChunkVector   = `UPDATE chunks SET vector = ?, embed_model = ?, embed_dim = ? WHERE chunk_id = ?`

	sqlStatsBySubpath = `SELECT subpath, COUNT(DISTINCT CASE WHEN doc_kind = 'memo' THEN memo_id END), COUNT(DISTINCT CASE WHEN doc_kind = 'event' THEN memo_id END), COUNT(*), SUM(CASE WHEN ` + sqlPendingPredicate + ` THEN 1 ELSE 0 END) FROM chunks GROUP BY subpath ORDER BY subpath`

	// Tombstoning addresses memo FILES only: event documents are never
	// rewritten (the log is append-only; erasure is a segment delete).
	sqlSelectPathsByMemoIDs   = `SELECT path FROM memos WHERE doc_kind = 'memo' AND memo_id IN (%s)`
	sqlSelectIDPathByMemoIDs  = `SELECT memo_id, path FROM memos WHERE memo_id IN (%s)`
	sqlSelectPathsBySourceIDs = `SELECT DISTINCT m.path FROM memos m JOIN chunks c ON c.memo_id = m.memo_id WHERE m.doc_kind = 'memo' AND c.source_id IN (%s)`
)

// pendingChunk is one chunk awaiting (re-)embedding.
type pendingChunk struct {
	ChunkID string
	Text    string
}

// selectPendingChunks returns up to limit active chunks whose vector is missing
// or stamped with a different model/dimension, in deterministic chunk-id order.
func (s *Store) selectPendingChunks(ctx context.Context, model string, dim, limit int) ([]pendingChunk, error) {
	rows, err := s.db.QueryContext(ctx, sqlSelectPendingChunks, string(MemoStatusActive), model, dim, limit)
	if err != nil {
		return nil, wrapStoreError(err, "select pending chunks")
	}
	defer func() { _ = rows.Close() }()
	var out []pendingChunk
	for rows.Next() {
		var p pendingChunk
		if err := rows.Scan(&p.ChunkID, &p.Text); err != nil {
			return nil, wrapStoreError(err, "scan pending chunk")
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStoreError(err, "iterate pending chunks")
	}
	return out, nil
}

// countPendingEmbeds counts active chunks awaiting (re-)embedding — the health
// surface's PendingEmbeds axis, same predicate as backfill.
func (s *Store) countPendingEmbeds(ctx context.Context, model string, dim int) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, sqlCountPendingChunks, string(MemoStatusActive), model, dim).Scan(&n); err != nil {
		return 0, wrapStoreError(err, "count pending chunks")
	}
	return n, nil
}

// updateChunkVectors stamps freshly embedded vectors (+ model/dim) onto their
// chunks in ONE transaction — a backfill batch lands atomically or not at all.
func (s *Store) updateChunkVectors(ctx context.Context, model string, dim int, recs []VectorRecord) (err error) {
	if len(recs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapStoreError(err, "begin backfill tx")
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	for _, rec := range recs {
		// A provider of the host may misbehave: a vector of the wrong width would
		// be stored as good and never be found.
		if len(rec.Vector) != dim {
			return newDimMismatchError(strconv.Itoa(dim), strconv.Itoa(len(rec.Vector)))
		}
		if _, err = tx.ExecContext(ctx, sqlUpdateChunkVector, encodeVector(rec.Vector), model, dim, rec.ChunkID); err != nil {
			return wrapStoreError(err, "update chunk vector")
		}
	}
	if err = tx.Commit(); err != nil {
		return wrapStoreError(err, "commit backfill tx")
	}
	return nil
}

// SubpathStats is one row of the per-subpath collection statistics ("" = the
// collection root). Denominators differ BY DESIGN: Memos/Chunks count every
// lifecycle status (held/tombstoned rows are operator-visible inventory),
// while PendingEmbeds is ACTIVE-only — the same predicate backfill and health
// use, i.e. the backlog that can actually drain.
type SubpathStats struct {
	Subpath       string `json:"subpath"`
	Memos         int    `json:"memos"`
	Events        int    `json:"events"`
	Chunks        int    `json:"chunks"`
	PendingEmbeds int    `json:"pending_embeds"`
}

// statsBySubpath aggregates memo/chunk/pending counts per subpath.
func (s *Store) statsBySubpath(ctx context.Context, model string, dim int) ([]SubpathStats, error) {
	rows, err := s.db.QueryContext(ctx, sqlStatsBySubpath, string(MemoStatusActive), model, dim)
	if err != nil {
		return nil, wrapStoreError(err, "stats query")
	}
	defer func() { _ = rows.Close() }()
	var out []SubpathStats
	for rows.Next() {
		var st SubpathStats
		if err := rows.Scan(&st.Subpath, &st.Memos, &st.Events, &st.Chunks, &st.PendingEmbeds); err != nil {
			return nil, wrapStoreError(err, "scan stats row")
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStoreError(err, "iterate stats rows")
	}
	return out, nil
}

// memoPathsByMemoIDs resolves memo IDs to their indexed file paths. Unknown IDs
// resolve to nothing (idempotent tombstoning treats them as no-ops, not errors).
func (s *Store) memoPathsByMemoIDs(ctx context.Context, memoIDs []string) ([]string, error) {
	return s.collectPaths(ctx, sqlSelectPathsByMemoIDs, memoIDs)
}

// memoPathsBySourceIDs resolves source IDs to the distinct memo file paths whose
// chunks carry them.
func (s *Store) memoPathsBySourceIDs(ctx context.Context, sourceIDs []string) ([]string, error) {
	return s.collectPaths(ctx, sqlSelectPathsBySourceIDs, sourceIDs)
}

// memoCurrentPathByID resolves memo IDs to their CURRENT indexed path,
// keyed by id (unlike memoPathsByMemoIDs, which returns a deduped path
// set). Unknown IDs are simply absent. Used by the reconcile
// vanished-file pass to distinguish a truly-deleted memo from one whose
// file MOVED and was re-ingested under the same id earlier in the run.
func (s *Store) memoCurrentPathByID(ctx context.Context, memoIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(memoIDs))
	for _, batch := range batchStrings(memoIDs, inClauseBatch) {
		stmt := strings.Replace(sqlSelectIDPathByMemoIDs, "%s", repeatPlaceholders(len(batch)), 1)
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, stmt, args...)
		if err != nil {
			return nil, wrapStoreError(err, "select memo id paths")
		}
		for rows.Next() {
			var id, path string
			if err := rows.Scan(&id, &path); err != nil {
				_ = rows.Close()
				return nil, wrapStoreError(err, "scan memo id path")
			}
			if out[id], err = s.filePath(path); err != nil {
				_ = rows.Close()
				return nil, err
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, wrapStoreError(err, "iterate memo id paths")
		}
		_ = rows.Close()
	}
	return out, nil
}

func (s *Store) collectPaths(ctx context.Context, tmpl string, ids []string) ([]string, error) {
	seen := make(map[string]bool)
	for _, batch := range batchStrings(ids, inClauseBatch) {
		stmt := strings.Replace(tmpl, "%s", repeatPlaceholders(len(batch)), 1)
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, stmt, args...)
		if err != nil {
			return nil, wrapStoreError(err, "select memo paths")
		}
		for rows.Next() {
			var path string
			if err := rows.Scan(&path); err != nil {
				_ = rows.Close()
				return nil, wrapStoreError(err, "scan memo path")
			}
			if path, err = s.filePath(path); err != nil {
				_ = rows.Close()
				return nil, err
			}
			seen[path] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, wrapStoreError(err, "iterate memo paths")
		}
		_ = rows.Close()
	}
	out := make([]string, 0, len(seen))
	for path := range seen {
		out = append(out, path)
	}
	sort.Strings(out)
	return out, nil
}
