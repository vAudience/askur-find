// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/askurfindtest"
)

// testRetrievalConfig is the minimal config the retriever tests run with;
// Optional fields resolve to defaults.
func testRetrievalConfig() RetrievalConfig {
	return RetrievalConfig{DefaultMode: string(RetrieveModeSemantic), TopK: 10}
}

func TestRetrieve_ModesAndUnsupported(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	ingestFixture(t, s, emb, baseFM("mem_alpha"), "alpha unique deployment content")
	ingestFixture(t, s, emb, baseFM("mem_beta"), "beta distinct beverage content")

	r := NewRetriever(s, s, emb, testRetrievalConfig())

	// semantic: query equal to a doc's text ranks that doc first (fake cosine=1).
	sem, err := r.Retrieve(ctx, RetrieveRequest{Query: "alpha unique deployment content", Mode: RetrieveModeSemantic, TopK: 2})
	require.NoError(t, err)
	require.NotEmpty(t, sem)
	assert.Equal(t, "mem_alpha", sem[0].Chunk.MemoID)

	// lexical
	lex, err := r.Retrieve(ctx, RetrieveRequest{Query: "beverage", Mode: RetrieveModeLexical, TopK: 2})
	require.NoError(t, err)
	require.Len(t, lex, 1)
	assert.Equal(t, "mem_beta", lex[0].Chunk.MemoID)

	// hybrid returns fused results
	hyb, err := r.Retrieve(ctx, RetrieveRequest{Query: "alpha unique deployment content", Mode: RetrieveModeHybrid, TopK: 2})
	require.NoError(t, err)
	assert.NotEmpty(t, hyb)

	// list
	lst, err := r.Retrieve(ctx, RetrieveRequest{Mode: RetrieveModeList, TopK: 10})
	require.NoError(t, err)
	assert.Len(t, lst, 2)

	// unknown mode still rejected
	_, err = r.Retrieve(ctx, RetrieveRequest{Query: "x", Mode: RetrieveMode("bogus"), TopK: 2})
	assert.Error(t, err)
}

func TestFuseScores_UnionAndSemanticPrimacy(t *testing.T) {
	r := &retriever{params: resolveRetrievalParams(RetrievalConfig{})}
	// Legs carry Score (the leg's rank key) + their raw per-kind score.
	sem := []ScoredChunk{
		{Chunk: Chunk{ID: "a"}, Score: 0.9, VectorScore: 0.9},
		{Chunk: Chunk{ID: "b"}, Score: 0.8, VectorScore: 0.8},
	}
	lex := []ScoredChunk{
		{Chunk: Chunk{ID: "b"}, Score: 5, LexicalScore: 5},
		{Chunk: Chunk{ID: "c"}, Score: 4, LexicalScore: 4},
	}
	out := r.fuseScores(sem, lex, 10)

	// Union of all three ids.
	ids := map[string]bool{}
	for _, sc := range out {
		ids[sc.Chunk.ID] = true
	}
	assert.Len(t, ids, 3, "fusion unions both lists")

	// Semantic-primary: a real cosine gap (0.9 vs 0.8) must NOT be flipped by
	// lexical presence — b earns only the ε tie-break, never a 0.3 budget.
	// a = 0.7·0.9 = 0.63 > b = 0.7·0.8 + 0.01·1.0 = 0.57 > c (ε·0, rejected).
	assert.Equal(t, "a", out[0].Chunk.ID, "lexical presence must not flip a real semantic gap")
	assert.Equal(t, "b", out[1].Chunk.ID)
	expectedB := defaultSemanticWeight*0.8 + lexTieBreakWeight*1.0
	assert.InDelta(t, expectedB, out[1].Score, 1e-9)
}

func TestFuseScores_TieBreaksTowardLiteralMatch(t *testing.T) {
	r := &retriever{params: resolveRetrievalParams(RetrievalConfig{})}
	sem := []ScoredChunk{
		{Chunk: Chunk{ID: "plain"}, Score: 0.80, VectorScore: 0.80},
		{Chunk: Chunk{ID: "literal"}, Score: 0.80, VectorScore: 0.80},
	}
	lex := []ScoredChunk{{Chunk: Chunk{ID: "literal"}, Score: 3, LexicalScore: 3}}
	out := r.fuseScores(sem, lex, 2)
	assert.Equal(t, "literal", out[0].Chunk.ID, "exact cosine tie breaks toward the literal match")
}

// TestFuseScores_SemanticTopBeatsLexicalDecoys: an answer that shares no word
// with the query must beat chunks that merely repeat its words, also when the
// cosine values lie close together.
func TestFuseScores_SemanticTopBeatsLexicalDecoys(t *testing.T) {
	r := &retriever{params: resolveRetrievalParams(RetrievalConfig{})}
	sem := []ScoredChunk{
		{Chunk: Chunk{ID: "target"}, Score: 0.62, VectorScore: 0.62},
		{Chunk: Chunk{ID: "decoy1"}, Score: 0.55, VectorScore: 0.55},
		{Chunk: Chunk{ID: "decoy2"}, Score: 0.54, VectorScore: 0.54},
	}
	lex := []ScoredChunk{
		{Chunk: Chunk{ID: "decoy1"}, Score: 9, LexicalScore: 9},
		{Chunk: Chunk{ID: "decoy2"}, Score: 8, LexicalScore: 8},
	}
	out := r.fuseScores(sem, lex, 3)
	// target 0.7·0.62 = 0.434 > decoy1 0.7·0.55 + 0.01·1.0 = 0.395.
	assert.Equal(t, "target", out[0].Chunk.ID, "semantic top hit must WIN fusion at compressed cosine gaps")
}

// TestFuseScores_EmptyLexicalLegIsExactlySemantic: hybrid must degrade to the
// semantic ordering when the lexical leg returns nothing (paraphrase class) —
// the "hybrid ≥ semantic" property by construction.
func TestFuseScores_EmptyLexicalLegIsExactlySemantic(t *testing.T) {
	r := &retriever{params: resolveRetrievalParams(RetrievalConfig{})}
	sem := []ScoredChunk{
		{Chunk: Chunk{ID: "a"}, Score: 0.9, VectorScore: 0.9},
		{Chunk: Chunk{ID: "b"}, Score: 0.7, VectorScore: 0.7},
		{Chunk: Chunk{ID: "c"}, Score: 0.5, VectorScore: 0.5},
	}
	out := r.fuseScores(sem, nil, 3)
	require.Len(t, out, 3)
	assert.Equal(t, []string{"a", "b", "c"},
		[]string{out[0].Chunk.ID, out[1].Chunk.ID, out[2].Chunk.ID})
}

// TestFuseScores_PendingEmbedFillsAtLexBudget: a pending-embed chunk (no
// vector — the embedder cannot see it) earns the full w_lex fill even when the
// semantic leg is non-empty; a semantically REJECTED chunk (has a vector,
// didn't make the leg) earns only the ε tie-break.
func TestFuseScores_PendingEmbedFillsAtLexBudget(t *testing.T) {
	r := &retriever{params: resolveRetrievalParams(RetrievalConfig{})}
	sem := []ScoredChunk{{Chunk: Chunk{ID: "seen"}, Score: 0.2, VectorScore: 0.2}}
	lex := []ScoredChunk{
		{Chunk: Chunk{ID: "pending", EmbedPending: true}, Score: 3, LexicalScore: 3},
		{Chunk: Chunk{ID: "rejected"}, Score: 2, LexicalScore: 2},
	}
	out := r.fuseScores(sem, lex, 3)
	require.Len(t, out, 3)
	byID := map[string]float64{}
	for _, sc := range out {
		byID[sc.Chunk.ID] = sc.Score
	}
	assert.InDelta(t, defaultLexicalWeight*1.0, byID["pending"], 1e-9, "pending-embed fill uses the w_lex budget")
	assert.InDelta(t, lexTieBreakWeight*0.0, byID["rejected"], 1e-9, "semantically rejected chunks get ε only")
}

// TestFuseScores_EmptySemanticLegIsPureLexical: the embedder-outage path —
// every lexical hit fills at w_lex, ordering preserved.
func TestFuseScores_EmptySemanticLegIsPureLexical(t *testing.T) {
	r := &retriever{params: resolveRetrievalParams(RetrievalConfig{})}
	lex := []ScoredChunk{
		{Chunk: Chunk{ID: "l1"}, Score: 5, LexicalScore: 5},
		{Chunk: Chunk{ID: "l2"}, Score: 3, LexicalScore: 3},
	}
	out := r.fuseScores(nil, lex, 3)
	require.Len(t, out, 2)
	assert.Equal(t, "l1", out[0].Chunk.ID)
	assert.InDelta(t, defaultLexicalWeight, out[0].Score, 1e-9)
}

// TestRetrieve_HybridDegradesToLexicalOnEmbedderOutage: hybrid's contract is
// graceful degradation — a dead embedder at query time yields the lexical
// ranking instead of an error. (Semantic mode still fails loudly: an explicit
// semantic ask cannot be served.)
func TestRetrieve_HybridDegradesToLexicalOnEmbedderOutage(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	ingestFixture(t, s, emb, baseFM("mem_beta"), "beta distinct beverage content")

	down := askurfindtest.NewFailingEmbedder(testDim)
	r := NewRetriever(s, s, down, testRetrievalConfig())

	out, err := r.Retrieve(ctx, RetrieveRequest{Query: "beverage", Mode: RetrieveModeHybrid, TopK: 5})
	require.NoError(t, err, "hybrid must degrade, not fail, on embedder outage")
	require.Len(t, out, 1)
	assert.Equal(t, "mem_beta", out[0].Chunk.MemoID)

	_, err = r.Retrieve(ctx, RetrieveRequest{Query: "beverage", Mode: RetrieveModeSemantic, TopK: 5})
	assert.Error(t, err, "explicit semantic mode fails loudly when the embedder is down")
}
