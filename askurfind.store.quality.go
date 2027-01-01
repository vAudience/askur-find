// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"strings"
	"time"
)

// Reads for chain mode, section expansion and MMR.

// sqlCandidatesMatchingSuffix adds the literal substring to the WHERE clause of
// the filter. Both sides are lowered with LOWER(), and wildcards are escaped. It
// scans the text of every chunk that passes the filter.
const sqlCandidatesMatchingSuffix = ` AND LOWER(text) LIKE ? ESCAPE '` + likeEscapeChar + `'`

// CandidatesMatching is Candidates narrowed to chunks whose text contains the
// literal substring (case-insensitive) — chain mode's narrowing stage.
func (s *Store) CandidatesMatching(ctx context.Context, f Filter, literal string) ([]string, error) {
	if err := f.check(); err != nil {
		return nil, err
	}
	// buildFilterWhere always emits at least the default status clause, so the
	// returned WHERE is never empty and the AND suffix below is always valid.
	where, args := buildFilterWhere(f, time.Now().Unix())
	pattern := likeContainsWildcard + escapeLike(strings.ToLower(literal)) + likeContainsWildcard
	args = append(args, pattern)
	rows, err := s.db.QueryContext(ctx, sqlCandidatesPrefix+where+sqlCandidatesMatchingSuffix, args...)
	if err != nil {
		return nil, wrapStoreError(err, "candidates-matching query")
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrapStoreError(err, "scan matching candidate")
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStoreError(err, "iterate matching candidates")
	}
	return ids, nil
}

// likeContainsWildcard wraps an escaped literal into a contains-LIKE pattern.
const likeContainsWildcard = "%"

// ChunksByMemoIDs returns each memo's chunks ordered by seq — the batched
// sibling fetch behind parent-section expansion (one query per ID batch, never
// one per hit).
func (s *Store) ChunksByMemoIDs(ctx context.Context, memoIDs []string) (map[string][]Chunk, error) {
	out := make(map[string][]Chunk, len(memoIDs))
	for _, batch := range batchStrings(memoIDs, inClauseBatch) {
		stmt := sqlSelectChunkCols + " WHERE memo_id IN (" + repeatPlaceholders(len(batch)) + ") ORDER BY memo_id, seq"
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		chunks, err := s.queryChunks(ctx, stmt, args)
		if err != nil {
			return nil, err
		}
		for _, c := range chunks {
			out[c.MemoID] = append(out[c.MemoID], c)
		}
	}
	return out, nil
}

const sqlSelectVectorsPrefix = `SELECT chunk_id, vector FROM chunks WHERE vector IS NOT NULL AND chunk_id IN (`

// VectorsByChunkID returns stored vectors for the given chunk IDs. Chunks
// without a vector (pending embedding) are absent from the map — MMR treats
// them as diversity-neutral.
func (s *Store) VectorsByChunkID(ctx context.Context, chunkIDs []string) (map[string][]float32, error) {
	out := make(map[string][]float32, len(chunkIDs))
	for _, batch := range batchStrings(chunkIDs, inClauseBatch) {
		stmt := sqlSelectVectorsPrefix + repeatPlaceholders(len(batch)) + ")"
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, stmt, args...)
		if err != nil {
			return nil, wrapStoreError(err, "vectors-by-id query")
		}
		for rows.Next() {
			var id string
			var blob []byte
			if err := rows.Scan(&id, &blob); err != nil {
				_ = rows.Close()
				return nil, wrapStoreError(err, "scan vector row")
			}
			if vec, ok := decodeVector(blob); ok {
				out[id] = vec
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, wrapStoreError(err, "iterate vector rows")
		}
		_ = rows.Close()
	}
	return out, nil
}
