// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---- normalizeScores ----

func TestNormalizeScores(t *testing.T) {
	t.Run("max-scale preserves ratios", func(t *testing.T) {
		s := []ScoredChunk{{Score: 10}, {Score: 5}, {Score: 0}}
		normalizeScores(s)
		assert.Equal(t, 1.0, s[0].Score)
		assert.Equal(t, 0.5, s[1].Score)
		assert.Equal(t, 0.0, s[2].Score)
	})
	t.Run("near-ties stay near (never min-max stretched)", func(t *testing.T) {
		s := []ScoredChunk{{Score: 1.00}, {Score: 0.97}}
		normalizeScores(s)
		assert.Equal(t, 1.0, s[0].Score)
		assert.InDelta(t, 0.97, s[1].Score, 1e-9, "a 3% gap must stay a 3% gap")
	})
	t.Run("negatives clamp to zero", func(t *testing.T) {
		s := []ScoredChunk{{Score: 0.4}, {Score: -0.2}}
		normalizeScores(s)
		assert.Equal(t, 1.0, s[0].Score)
		assert.Equal(t, 0.0, s[1].Score)
	})
	t.Run("degenerate all-nonpositive normalizes to 1.0", func(t *testing.T) {
		s := []ScoredChunk{{Score: 0}, {Score: -1}}
		normalizeScores(s)
		assert.Equal(t, 1.0, s[0].Score)
		assert.Equal(t, 1.0, s[1].Score)
	})
	t.Run("empty is a no-op", func(t *testing.T) {
		normalizeScores(nil)
	})
}

// ---- rerank ----

func rerankTestParams() retrievalParams {
	return resolveRetrievalParams(RetrievalConfig{})
}

func scoredWithMeta(id string, score, conf, imp float64, age time.Duration, now time.Time) ScoredChunk {
	return ScoredChunk{
		Chunk: Chunk{ID: id, Frontmatter: MemoFrontmatter{
			Confidence: conf, Importance: imp, CreatedAt: now.Add(-age),
		}},
		Score: score,
	}
}

func TestRerank_NeutralMetadataKeepsOrdering(t *testing.T) {
	now := time.Now()
	p := rerankTestParams()
	// Both chunks perfectly neutral: conf/imp 0.5, age exactly one half-life
	// (recency 0.5) → factor exactly 1.0, ordering by score untouched.
	s := []ScoredChunk{
		scoredWithMeta("hi", 0.9, 0.5, 0.5, p.recencyHalfLife, now),
		scoredWithMeta("lo", 0.4, 0.5, 0.5, p.recencyHalfLife, now),
	}
	rerankScored(s, p, now)
	assert.Equal(t, "hi", s[0].Chunk.ID)
	assert.InDelta(t, 1.0, s[0].RerankFactor, 1e-9)
	assert.InDelta(t, 1.0, s[1].RerankFactor, 1e-9)
}

func TestRerank_FreshHighConfidenceFlipsNearTie(t *testing.T) {
	now := time.Now()
	p := rerankTestParams()
	// stale/low-confidence slightly ahead on raw score; fresh/high-confidence
	// must flip past it after the boost.
	stale := scoredWithMeta("stale", 1.00, 0.2, 0.5, 10*p.recencyHalfLife, now)
	fresh := scoredWithMeta("fresh", 0.97, 0.9, 0.5, 0, now)
	s := []ScoredChunk{stale, fresh}
	rerankScored(s, p, now)
	assert.Equal(t, "fresh", s[0].Chunk.ID, "fresh high-confidence must outrank stale low-confidence near-tie")
	assert.Greater(t, s[0].RerankFactor, 1.0)
	assert.Less(t, s[1].RerankFactor, 1.0)
}

func TestRerankFactor_FloorHolds(t *testing.T) {
	now := time.Now()
	// Pathological weights would drive the factor negative without the floor.
	p := resolveRetrievalParams(RetrievalConfig{
		ConfidenceWeight: 1.4, ImportanceWeight: 1.4, RecencyWeight: 1.0,
	})
	fm := MemoFrontmatter{Confidence: 0, Importance: 0, CreatedAt: now.Add(-100 * p.recencyHalfLife)}
	f := rerankFactor(&fm, p, now)
	assert.Equal(t, rerankFactorFloor, f)
}

func TestRecencyScore(t *testing.T) {
	now := time.Now()
	half := 90 * 24 * time.Hour
	assert.InDelta(t, 1.0, recencyScore(now, now, half), 1e-9)
	assert.InDelta(t, 0.5, recencyScore(now.Add(-half), now, half), 1e-9)
	assert.InDelta(t, 0.25, recencyScore(now.Add(-2*half), now, half), 1e-9)
	// future timestamps clamp to 1.0, never boost above "new"
	assert.InDelta(t, 1.0, recencyScore(now.Add(half), now, half), 1e-9)
	// degenerate half-life contributes nothing (center)
	assert.InDelta(t, rerankCenter, recencyScore(now, now, 0), 1e-9)
}

// ---- retrieval pipeline with rerank (real store, fake embedder) ----

func TestRetrieve_RerankOnSemantic(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()

	// Same text twice (identical fake embedding → identical cosine): the
	// higher-confidence, newer memo must rank first ONLY under rerank.
	oldFM := baseFM("mem_old")
	oldFM.Confidence = 0.2
	oldFM.CreatedAt = time.Now().Add(-365 * 24 * time.Hour)
	newFM := baseFM("mem_new")
	newFM.Confidence = 0.95
	newFM.CreatedAt = time.Now()
	ingestFixture(t, s, emb, oldFM, "shared duplicate ranking content")
	ingestFixture(t, s, emb, newFM, "shared duplicate ranking content")

	r := NewRetriever(s, s, emb, testRetrievalConfig())
	reranked, err := r.Retrieve(ctx, RetrieveRequest{
		Query: "shared duplicate ranking content", Mode: RetrieveModeSemantic, TopK: 2, Rerank: true,
	})
	require.NoError(t, err)
	require.Len(t, reranked, 2)
	assert.Equal(t, "mem_new", reranked[0].Chunk.MemoID, "rerank must prefer fresh high-confidence at equal similarity")
	assert.NotZero(t, reranked[0].RerankFactor)
}

// ---- MMR ----

func TestMMRSelect_CollapsesNearDuplicates(t *testing.T) {
	// Duplicate pair (identical vectors) at rel 1.0/0.95 + a distinct chunk at
	// rel 0.8: the duplicate's MMR value collapses under the similarity penalty
	// (0.7·0.95 − 0.3·1.0 = 0.365) and the distinct chunk (0.7·0.8 = 0.56) must
	// take the second slot.
	scored := []ScoredChunk{
		{Chunk: Chunk{ID: "dup_a"}, Score: 1.0},
		{Chunk: Chunk{ID: "dup_b"}, Score: 0.95},
		{Chunk: Chunk{ID: "distinct"}, Score: 0.8},
	}
	vectors := fakeVectorStore{
		"dup_a":    {1, 0, 0, 0},
		"dup_b":    {1, 0, 0, 0},
		"distinct": {0, 1, 0, 0},
	}
	out, err := mmrSelect(context.Background(), vectors, scored, 2, defaultMMRLambda)
	require.NoError(t, err)
	require.Len(t, out, 2)
	assert.Equal(t, "dup_a", out[0].Chunk.ID)
	assert.Equal(t, "distinct", out[1].Chunk.ID, "MMR must diversify past the near-duplicate")
}

func TestRetrieve_DiversifyPipelineRuns(t *testing.T) {
	// End-to-end Diversify over the real store: widened fetch → normalize →
	// MMR → TopK. Asserts the pipeline wiring, not a specific collapse.
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	ingestFixture(t, s, emb, baseFM("mem_one"), "alpha content body about deployments")
	ingestFixture(t, s, emb, baseFM("mem_two"), "beta content body about beverages")
	ingestFixture(t, s, emb, baseFM("mem_three"), "gamma content body about contracts")

	r := NewRetriever(s, s, emb, testRetrievalConfig())
	out, err := r.Retrieve(ctx, RetrieveRequest{
		Query: "alpha content body about deployments", Mode: RetrieveModeSemantic,
		TopK: 2, Diversify: true,
	})
	require.NoError(t, err)
	require.Len(t, out, 2)
	assert.Equal(t, "mem_one", out[0].Chunk.MemoID, "highest-relevance hit still leads")
}

func TestMMRSelect_PendingEmbedIsNeutralNotFlooding(t *testing.T) {
	// Three chunks: two embedded (near-identical), one pending (no vector).
	// The pending chunk ranks by pure λ·rel — with a LOW relevance it must NOT
	// beat the diverse embedded chunk (max-diverse treatment would flood it in).
	scored := []ScoredChunk{
		{Chunk: Chunk{ID: "emb_top"}, Score: 1.0},
		{Chunk: Chunk{ID: "emb_dup"}, Score: 0.95},
		{Chunk: Chunk{ID: "pending", EmbedPending: true}, Score: 0.1},
	}
	vectors := fakeVectorStore{
		"emb_top": {1, 0, 0, 0},
		"emb_dup": {1, 0, 0, 0}, // identical to emb_top → full diversity penalty
	}
	out, err := mmrSelect(context.Background(), vectors, scored, 2, defaultMMRLambda)
	require.NoError(t, err)
	require.Len(t, out, 2)
	// emb_top picked first (highest rel). Then: emb_dup = 0.7·0.95 − 0.3·1.0 =
	// 0.365; pending = 0.7·0.1 = 0.07 → emb_dup still wins. Pending is neutral,
	// not privileged.
	assert.Equal(t, "emb_top", out[0].Chunk.ID)
	assert.Equal(t, "emb_dup", out[1].Chunk.ID)
}

// fakeVectorStore satisfies VectorStore for MMR unit tests (SearchFiltered is
// never called by mmrSelect).
type fakeVectorStore map[string][]float32

func (f fakeVectorStore) SearchFiltered(context.Context, []float32, []string, int) ([]ScoredChunk, error) {
	panic("not used by mmrSelect")
}

func (f fakeVectorStore) VectorsByChunkID(_ context.Context, ids []string) (map[string][]float32, error) {
	out := make(map[string][]float32)
	for _, id := range ids {
		if v, ok := f[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}
