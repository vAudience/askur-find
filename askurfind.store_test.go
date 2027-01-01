// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/stretchr/testify/require"
	"github.com/vAudience/askur-find/askurfindtest"
)

const testDim = 16

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return newTestStoreIn(t, t.TempDir())
}

func newTestStoreIn(t *testing.T, folder string) *Store {
	t.Helper()
	s, err := OpenStore(folder, testDim)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// ingestFixture builds a memo with one chunk and a fake vector, then stores it.
func ingestFixture(t *testing.T, s *Store, emb *askurfindtest.FakeEmbedder, fm MemoFrontmatter, text string) {
	t.Helper()
	chunk := Chunk{ID: NewChunkID(), MemoID: fm.ID, Seq: 0, Text: text, ContentHash: contentHash(text), Frontmatter: fm}
	vec, err := emb.EmbedDocuments(context.Background(), []string{text})
	require.NoError(t, err)
	require.NoError(t, s.IngestMemo(context.Background(), &MemoIngest{
		MemoID: fm.ID, Path: filepath.Join(s.folder, fm.ID+".memo.md"), Mtime: 1, MemoHash: contentHash(text),
		Chunks: []Chunk{chunk}, Vectors: map[string][]float32{chunk.ID: vec[0]},
	}))
}

func baseFM(id string) MemoFrontmatter {
	return MemoFrontmatter{
		ID: id, SourceKind: SourceKindUserNote, CreatedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
		Scope: ScopeProject, MemoryType: MemoryTypeFact, Sensitivity: SensitivityInternal,
		Status: MemoStatusActive, Confidence: 0.8, Importance: 0.5,
	}
}

func TestCandidates_StatusAndExpiryDefaults(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()

	active := baseFM("mem_active")
	ingestFixture(t, s, emb, active, "active content")

	superseded := baseFM("mem_superseded")
	superseded.Status = MemoStatusSuperseded
	ingestFixture(t, s, emb, superseded, "superseded content")

	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	expired := baseFM("mem_expired")
	expired.ExpiresAt = &past
	ingestFixture(t, s, emb, expired, "expired content")

	// Default filter: only the active, non-expired memo's chunk.
	ids, err := s.Candidates(ctx, Filter{})
	require.NoError(t, err)
	assert.Len(t, ids, 1, "superseded + expired excluded by default")

	// Explicit status override surfaces superseded.
	got, err := s.Candidates(ctx, Filter{Statuses: []MemoStatus{MemoStatusSuperseded}})
	require.NoError(t, err)
	assert.Len(t, got, 1)

	// IncludeExpired surfaces the expired one too.
	all, err := s.Candidates(ctx, Filter{IncludeExpired: true})
	require.NoError(t, err)
	assert.Len(t, all, 2, "active + expired (superseded still excluded by status default)")
}

func TestCandidates_EntityAndScopeFilters(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()

	a := baseFM("mem_a")
	a.Entities = []string{"sam", "acme"}
	a.Scope = ScopeProject
	ingestFixture(t, s, emb, a, "content a")

	b := baseFM("mem_b")
	b.Entities = []string{"acme"}
	b.Scope = ScopeGlobal
	ingestFixture(t, s, emb, b, "content b")

	ids, err := s.Candidates(ctx, Filter{EntitiesAny: []string{"sam"}})
	require.NoError(t, err)
	require.Len(t, ids, 1)

	ids, err = s.Candidates(ctx, Filter{Scopes: []Scope{ScopeGlobal}})
	require.NoError(t, err)
	require.Len(t, ids, 1)

	ids, err = s.Candidates(ctx, Filter{EntitiesAny: []string{"sam", "acme"}})
	require.NoError(t, err)
	assert.Len(t, ids, 2, "ANY-membership matches either")
}

func TestLexical_BM25RanksAndFilters(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	ingestFixture(t, s, emb, baseFM("mem_deploy"), "rolling back a broken deployment release")
	ingestFixture(t, s, emb, baseFM("mem_coffee"), "morning espresso beverage preference")

	res, err := s.Lexical(ctx, "deployment", Filter{}, 10)
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, "mem_deploy", res[0].Chunk.MemoID)
	assert.Greater(t, res[0].LexicalScore, 0.0, "bm25 negated to positive relevance")
}

func TestSearchFiltered_CosineTopKAndDimGuard(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	ingestFixture(t, s, emb, baseFM("mem_1"), "alpha text")
	ingestFixture(t, s, emb, baseFM("mem_2"), "beta text")

	// Query identical to mem_1's text → cosine 1.0 → ranks first.
	q, err := emb.EmbedQuery(ctx, "alpha text")
	require.NoError(t, err)
	res, err := s.SearchFiltered(ctx, q, nil, 2)
	require.NoError(t, err)
	require.Len(t, res, 2)
	assert.Equal(t, "mem_1", res[0].Chunk.MemoID)
	assert.InDelta(t, 1.0, res[0].VectorScore, 1e-5)

	// Wrong query dimension → ASKUR_FIND_DIM_MISMATCH.
	_, err = s.SearchFiltered(ctx, make([]float32, testDim+1), nil, 2)
	assert.Error(t, err)
}

func TestIngestMemo_Idempotent_NoDuplicateChunksOrFTS(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	fm := baseFM("mem_dup")

	ingestFixture(t, s, emb, fm, "initial alpha wording")
	ingestFixture(t, s, emb, fm, "revised beta wording")

	ids, err := s.Candidates(ctx, Filter{})
	require.NoError(t, err)
	assert.Len(t, ids, 1, "re-ingest replaces, does not duplicate chunks")

	// FTS must not retain the stale text (disjoint vocab so the match is unambiguous).
	stale, err := s.Lexical(ctx, "alpha", Filter{}, 10)
	require.NoError(t, err)
	assert.Empty(t, stale, "stale FTS rows evicted on re-ingest")

	fresh, err := s.Lexical(ctx, "beta", Filter{}, 10)
	require.NoError(t, err)
	assert.Len(t, fresh, 1)
}

func TestDeleteMemos_AndKnownMemos(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	ingestFixture(t, s, emb, baseFM("mem_keep"), "keep me")
	ingestFixture(t, s, emb, baseFM("mem_drop"), "drop me")

	known, err := s.KnownMemos(ctx)
	require.NoError(t, err)
	assert.Len(t, known, 2)

	require.NoError(t, s.DeleteMemos(ctx, []string{"mem_drop"}))
	ids, err := s.Candidates(ctx, Filter{})
	require.NoError(t, err)
	assert.Len(t, ids, 1)
}

func TestList_SortAndLimit(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	hi := baseFM("mem_hi")
	hi.Importance = 0.9
	lo := baseFM("mem_lo")
	lo.Importance = 0.1
	ingestFixture(t, s, emb, hi, "high importance")
	ingestFixture(t, s, emb, lo, "low importance")

	res, err := s.List(ctx, ListRequest{SortBy: SortByImportance, Desc: true, Limit: 10})
	require.NoError(t, err)
	require.Len(t, res, 2)
	assert.Equal(t, "mem_hi", res[0].MemoID, "sorted by importance desc")
}
