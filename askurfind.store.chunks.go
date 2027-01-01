// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// score-kind selectors for populating the right raw-score field on ScoredChunk.
const (
	scoreKindVector  = "vector"
	scoreKindLexical = "lexical"
)

// sqlSelectChunkCols selects every chunk column except the vector BLOB (callers
// append WHERE/ORDER/LIMIT); the NULLness of the vector is projected as
// embed_pending (never for an empty metadata-only event chunk — there is
// nothing to embed). Column order MUST match scanChunk.
const sqlSelectChunkCols = `SELECT chunk_id, memo_id, seq, heading_path, text, content_hash, source_kind, origin, scope, scope_ref, memory_type, sensitivity, data_origin, project, status, confidence, importance, created_at, expires_at, source_id, ingested_at, derived, outcome, subpath, (vector IS NULL AND text <> '') AS embed_pending, doc_kind FROM chunks`

// queryChunks runs a chunk SELECT and hydrates entities/topics for the results.
func (s *Store) queryChunks(ctx context.Context, query string, args []any) ([]Chunk, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapStoreError(err, "query chunks")
	}
	chunks, err := scanChunks(rows)
	if err != nil {
		return nil, err
	}
	if err := s.hydrateChildTerms(ctx, chunks); err != nil {
		return nil, err
	}
	if err := s.hydrateEvents(ctx, chunks); err != nil {
		return nil, err
	}
	return chunks, nil
}

func scanChunks(rows *sql.Rows) ([]Chunk, error) {
	defer func() { _ = rows.Close() }()
	var chunks []Chunk
	for rows.Next() {
		c, err := scanChunk(rows)
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, c)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStoreError(err, "iterate chunks")
	}
	return chunks, nil
}

func scanChunk(rows *sql.Rows) (Chunk, error) {
	var (
		c                     Chunk
		fm                    MemoFrontmatter
		headingPathJSON       string
		derivedJSON           string
		createdAt, ingestedAt int64
		expiresAt             sql.NullInt64
		sourceKind, scope     string
		memoryType, sensitiv  string
		status, docKind       string
	)
	if err := rows.Scan(
		&c.ID, &c.MemoID, &c.Seq, &headingPathJSON, &c.Text, &c.ContentHash,
		&sourceKind, &fm.Origin, &scope, &fm.ScopeRef, &memoryType, &sensitiv,
		&fm.DataOrigin, &fm.Project, &status, &fm.Confidence, &fm.Importance,
		&createdAt, &expiresAt, &fm.SourceID, &ingestedAt, &derivedJSON,
		&fm.Outcome, &c.Subpath, &c.EmbedPending, &docKind,
	); err != nil {
		return Chunk{}, wrapStoreError(err, "scan chunk")
	}
	fm.ID = c.MemoID
	fm.SourceKind = SourceKind(sourceKind)
	fm.Scope = Scope(scope)
	fm.MemoryType = MemoryType(memoryType)
	fm.Sensitivity = Sensitivity(sensitiv)
	fm.Status = MemoStatus(status)
	fm.CreatedAt = time.Unix(createdAt, 0).UTC()
	fm.IngestedAt = time.Unix(ingestedAt, 0).UTC()
	if expiresAt.Valid {
		t := time.Unix(expiresAt.Int64, 0).UTC()
		fm.ExpiresAt = &t
	}
	fm.Derived = parseJSONMap(derivedJSON)
	c.HeadingPath = parseJSONArray(headingPathJSON)
	c.DocKind = DocKind(docKind)
	c.Frontmatter = fm
	return c, nil
}

const (
	sqlSelectEntities = `SELECT chunk_id, entity FROM chunk_entities WHERE chunk_id IN (%s)`
	sqlSelectTopics   = `SELECT chunk_id, topic FROM chunk_topics WHERE chunk_id IN (%s)`
)

// hydrateChildTerms loads entities/topics for the given chunks (batched) and
// attaches them to each chunk's front-matter.
func (s *Store) hydrateChildTerms(ctx context.Context, chunks []Chunk) error {
	if len(chunks) == 0 {
		return nil
	}
	ids := make([]string, len(chunks))
	for i := range chunks {
		ids[i] = chunks[i].ID
	}
	entities, err := s.loadChildTerms(ctx, sqlSelectEntities, ids)
	if err != nil {
		return err
	}
	topics, err := s.loadChildTerms(ctx, sqlSelectTopics, ids)
	if err != nil {
		return err
	}
	for i := range chunks {
		chunks[i].Frontmatter.Entities = entities[chunks[i].ID]
		chunks[i].Frontmatter.Topics = topics[chunks[i].ID]
	}
	return nil
}

func (s *Store) loadChildTerms(ctx context.Context, tmpl string, ids []string) (map[string][]string, error) {
	out := make(map[string][]string)
	for _, batch := range batchStrings(ids, inClauseBatch) {
		stmt := strings.Replace(tmpl, "%s", repeatPlaceholders(len(batch)), 1)
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, stmt, args...)
		if err != nil {
			return nil, wrapStoreError(err, "load child terms")
		}
		for rows.Next() {
			var chunkID, term string
			if err := rows.Scan(&chunkID, &term); err != nil {
				_ = rows.Close()
				return nil, wrapStoreError(err, "scan child term")
			}
			out[chunkID] = append(out[chunkID], term)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, wrapStoreError(err, "iterate child terms")
		}
		_ = rows.Close()
	}
	return out, nil
}

// Get returns full chunks (with child terms) for the given IDs, in the input
// order. Missing IDs are skipped.
func (s *Store) Get(ctx context.Context, chunkIDs []string) ([]Chunk, error) {
	if len(chunkIDs) == 0 {
		return nil, nil
	}
	byID := make(map[string]Chunk)
	for _, batch := range batchStrings(chunkIDs, inClauseBatch) {
		stmt := sqlSelectChunkCols + " WHERE chunk_id IN (" + repeatPlaceholders(len(batch)) + ")"
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		chunks, err := s.queryChunks(ctx, stmt, args)
		if err != nil {
			return nil, err
		}
		for _, c := range chunks {
			byID[c.ID] = c
		}
	}
	ordered := make([]Chunk, 0, len(chunkIDs))
	for _, id := range chunkIDs {
		if c, ok := byID[id]; ok {
			ordered = append(ordered, c)
		}
	}
	return ordered, nil
}

// chunksToScored fetches chunks for the ranked IDs and wraps them as ScoredChunk,
// preserving the ranked order and setting the per-kind raw score + fused Score.
func (s *Store) chunksToScored(ctx context.Context, ids []string, scores map[string]float64, kind string) ([]ScoredChunk, error) {
	chunks, err := s.Get(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]ScoredChunk, 0, len(chunks))
	for _, c := range chunks {
		sc := ScoredChunk{Chunk: c, Score: scores[c.ID]}
		switch kind {
		case scoreKindVector:
			sc.VectorScore = scores[c.ID]
		case scoreKindLexical:
			sc.LexicalScore = scores[c.ID]
		}
		out = append(out, sc)
	}
	return out, nil
}

// topScoreIDs returns up to topK chunk IDs sorted by score descending (ties
// broken by ID for determinism).
func topScoreIDs(scores map[string]float64, topK int) []string {
	ids := make([]string, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if scores[ids[i]] != scores[ids[j]] {
			return scores[ids[i]] > scores[ids[j]]
		}
		return ids[i] < ids[j]
	})
	if topK > 0 && len(ids) > topK {
		ids = ids[:topK]
	}
	return ids
}

// ---- small encode/util helpers ----

func batchStrings(ids []string, size int) [][]string {
	if len(ids) == 0 {
		return nil
	}
	var out [][]string
	for start := 0; start < len(ids); start += size {
		end := start + size
		if end > len(ids) {
			end = len(ids)
		}
		out = append(out, ids[start:end])
	}
	return out
}

func repeatPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func expiresAtUnix(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Unix()
}

func jsonArray(v []string) string {
	if v == nil {
		v = []string{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func jsonMap(v map[string]string) string {
	if v == nil {
		v = map[string]string{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func parseJSONArray(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	_ = json.Unmarshal([]byte(s), &out)
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseJSONMap(s string) map[string]string {
	if s == "" {
		return nil
	}
	var out map[string]string
	_ = json.Unmarshal([]byte(s), &out)
	if len(out) == 0 {
		return nil
	}
	return out
}

// enum → string slice converters for IN-clause args.

func statusStrings(v []MemoStatus) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = string(x)
	}
	return out
}

func scopeStrings(v []Scope) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = string(x)
	}
	return out
}

func memoryTypeStrings(v []MemoryType) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = string(x)
	}
	return out
}

func sensitivityStrings(v []Sensitivity) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = string(x)
	}
	return out
}
