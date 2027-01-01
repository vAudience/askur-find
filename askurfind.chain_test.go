// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// Section expansion, chain mode, exact duplicates at ingest, and
// validation of the optional config fields.

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---- parent-section expansion ----

// multiChunkBody produces a section with several sibling chunks (min_chunk 40 /
// max_chunk small forces splits) plus a second section.
const expandMemoBody = `## Deployment
Step one of the deployment procedure explains preparing the release artifacts in detail so operators can follow along.
Step two of the deployment procedure explains verifying the staging environment thoroughly before any production traffic.
Step three of the deployment procedure explains the cutover and the rollback tripwires that guard the switch.
## Unrelated
A completely separate section about office plants and their watering schedule.`

func expandTestConfig() string {
	return `version: 1
collection: {name: "t", short_code: "t"}
embedding: {provider: "vllm", model: "m", dimensions: 16, base_url: "http://127.0.0.1:8000/v1", api_key: "unused-in-tests"}
chunking: {strategy: "markdown_heading", heading_levels: 3, max_chunk_chars: 140, min_chunk_chars: 20, overlap_chars: 0}
retrieval: {default_mode: "semantic", top_k: 5}
validation: {on_unknown_field: "warn", on_malformed: "error"}
`
}

func TestRetrieve_ExpandMergesSection(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, expandTestConfig())
	writeMemo(t, dir, "deploy.memo.md", memoContent("mem_deploy", expandMemoBody))
	c := openTestCollection(t, dir)
	_, err := c.Ingest(context.Background())
	require.NoError(t, err)

	hits, err := c.Retrieve(context.Background(), RetrieveRequest{
		Query: "Step two of the deployment procedure explains verifying the staging environment thoroughly before any production traffic.",
		Mode:  RetrieveModeSemantic, TopK: 5, Expand: true,
	})
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	top := hits[0]
	require.Equal(t, "mem_deploy", top.Chunk.MemoID)
	require.NotEmpty(t, top.ExpandedText, "expansion must produce section context")
	assert.Contains(t, top.ExpandedText, "Step one", "section siblings merged")
	assert.Contains(t, top.ExpandedText, "Step three", "section siblings merged")
	assert.NotContains(t, top.ExpandedText, "office plants", "expansion never crosses section boundaries")

	// De-overlap: any two hits from the same section → only the higher-ranked
	// one carries ExpandedText.
	sectionSeen := map[string]int{}
	for _, h := range hits {
		if h.ExpandedText != "" {
			sectionSeen[sectionKey(&h.Chunk)]++
		}
	}
	for key, n := range sectionSeen {
		assert.Equal(t, 1, n, "section %q expanded more than once", key)
	}
}

func TestMergeSection_CapAndContiguity(t *testing.T) {
	hit := Chunk{ID: "c1", MemoID: "m", Seq: 1, HeadingPath: []string{"S"}, Text: "BBBB"}
	siblings := []Chunk{
		{ID: "c0", MemoID: "m", Seq: 0, HeadingPath: []string{"S"}, Text: "AAAA"},
		hit,
		{ID: "c2", MemoID: "m", Seq: 2, HeadingPath: []string{"S"}, Text: "CCCC"},
		// gap in seq → never joined even in the same section
		{ID: "c4", MemoID: "m", Seq: 4, HeadingPath: []string{"S"}, Text: "EEEE"},
		// different section → never joined
		{ID: "c5", MemoID: "m", Seq: 5, HeadingPath: []string{"T"}, Text: "FFFF"},
	}
	merged := mergeSection(&hit, siblings, 1000)
	assert.Equal(t, "AAAA\n\nBBBB\n\nCCCC", merged)

	// Cap: with room for only one neighbor, growth stays bounded (alternating
	// growth tries after-first, then before).
	capped := mergeSection(&hit, siblings, 9)
	assert.Contains(t, capped, "BBBB")
	assert.LessOrEqual(t, len(strings.ReplaceAll(capped, expandJoinSep, "")), 9)

	// No joinable siblings → empty (ExpandedText must not duplicate Text).
	lone := Chunk{ID: "x", MemoID: "m", Seq: 9, HeadingPath: []string{"Z"}, Text: "solo"}
	assert.Empty(t, mergeSection(&lone, siblings, 1000))
}

// ---- chain mode ----

func TestRetrieve_ChainNarrowsThenRanks(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	ingestFixture(t, s, emb, baseFM("mem_err"), "the handler returns APP_ERR_TIMEOUT when the socket stalls")
	ingestFixture(t, s, emb, baseFM("mem_other"), "general error handling guidance for handlers")

	r := NewRetriever(s, s, emb, testRetrievalConfig())

	out, err := r.Retrieve(ctx, RetrieveRequest{
		Mode: RetrieveModeChain, Query: "timeout error", ExactPattern: "APP_ERR_TIMEOUT", TopK: 5,
	})
	require.NoError(t, err)
	require.Len(t, out, 1, "chain narrows to literal matches only")
	assert.Equal(t, "mem_err", out[0].Chunk.MemoID)

	// Case-insensitive literal.
	out, err = r.Retrieve(ctx, RetrieveRequest{
		Mode: RetrieveModeChain, Query: "timeout error", ExactPattern: "app_err_timeout", TopK: 5,
	})
	require.NoError(t, err)
	require.Len(t, out, 1)

	// Missing pattern / query → typed validation error.
	_, err = r.Retrieve(ctx, RetrieveRequest{Mode: RetrieveModeChain, Query: "x", TopK: 5})
	assert.Error(t, err)
	_, err = r.Retrieve(ctx, RetrieveRequest{Mode: RetrieveModeChain, ExactPattern: "x", TopK: 5})
	assert.Error(t, err)
}

func TestCandidatesMatching_WildcardsAreLiteral(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	ingestFixture(t, s, emb, baseFM("mem_pct"), "progress reached 100%_done today after the final batch")
	ingestFixture(t, s, emb, baseFM("mem_decoy"), "progress reached 100 done today after the final batch")

	ids, err := s.CandidatesMatching(ctx, Filter{}, "100%_done")
	require.NoError(t, err)
	require.Len(t, ids, 1, "% and _ must match literally, not as SQL wildcards")

	chunks, err := s.Get(ctx, ids)
	require.NoError(t, err)
	assert.Equal(t, "mem_pct", chunks[0].MemoID)
}

// ---- dedup-at-ingest (exact tier) ----

func TestIngest_ReportsNormalizedDuplicates(t *testing.T) {
	dir := t.TempDir()
	store := newTestStoreIn(t, dir)
	ing := NewIngester(store, newFakeEmbedder(testDim), testChunkCfg(), testEmbedCfg())
	ctx := context.Background()

	writeMemo(t, dir, "orig.memo.md", memoContent("mem_orig",
		"## Note\nTake a full snapshot of the stores nightly, and retain thirty daily snapshots."))
	// Same content, different case/whitespace/punctuation → same normalized hash.
	writeMemo(t, dir, "copy.memo.md", memoContent("mem_copy",
		"## Note\ntake a FULL   snapshot of the stores nightly and retain thirty daily snapshots!!!"))
	// Distinct content → no report.
	writeMemo(t, dir, "other.memo.md", memoContent("mem_other",
		"## Note\nCompletely unrelated content about the quarterly planning meeting agenda."))

	rep, err := ing.SyncFolder(ctx, dir, false)
	require.NoError(t, err)
	require.NotEmpty(t, rep.NearDuplicates, "normalized duplicate must be reported")
	pair := rep.NearDuplicates[0]
	dupSet := map[string]bool{pair.MemoID: true, pair.DupMemoID: true}
	assert.True(t, dupSet["mem_orig"] && dupSet["mem_copy"], "the orig/copy pair is the duplicate: %+v", pair)
	assert.NotEmpty(t, pair.DupPath)
	for _, p := range rep.NearDuplicates {
		assert.NotEqual(t, "mem_other", p.MemoID)
		assert.NotEqual(t, "mem_other", p.DupMemoID)
	}
}

func TestDedupNormHash(t *testing.T) {
	a, okA := dedupNormHash("Take a FULL   snapshot, of the stores nightly; retain thirty!")
	b, okB := dedupNormHash("take a full snapshot of the stores nightly retain thirty")
	require.True(t, okA)
	require.True(t, okB)
	assert.Equal(t, a, b, "case/whitespace/punctuation must not change the fingerprint")

	_, ok := dedupNormHash("too short")
	assert.False(t, ok, "short texts are not fingerprinted")

	c, okC := dedupNormHash("a genuinely different sentence about deployment rollbacks and tripwires")
	require.True(t, okC)
	assert.NotEqual(t, a, c)
}

func TestIngest_TombstonedNotReportedAsDuplicate(t *testing.T) {
	dir := t.TempDir()
	store := newTestStoreIn(t, dir)
	ing := NewIngester(store, newFakeEmbedder(testDim), testChunkCfg(), testEmbedCfg())
	ctx := context.Background()

	writeMemo(t, dir, "dead.memo.md", memoContentFull("mem_dead", "tombstoned", "",
		"## Note\nTake a full snapshot of the stores nightly, and retain thirty daily snapshots."))
	writeMemo(t, dir, "live.memo.md", memoContent("mem_live",
		"## Note\nTake a full snapshot of the stores nightly, and retain thirty daily snapshots."))

	rep, err := ing.SyncFolder(ctx, dir, false)
	require.NoError(t, err)
	assert.Empty(t, rep.NearDuplicates, "a tombstoned corpse colliding with a live memo is expected, not a finding")
}

// ---- config validation (optional fields, invariants) ----

func TestValidateConfig_OptionalFields(t *testing.T) {
	base := func() *Config {
		return &Config{
			Version:    1,
			Collection: CollectionConfig{Name: "t", ShortCode: "t"},
			Embedding:  EmbeddingConfig{Provider: "vllm", Model: "m", Dimensions: 16},
			Chunking:   ChunkingConfig{Strategy: "markdown_heading", HeadingLevels: 3, MaxChunkChars: 2000, MinChunkChars: 200},
			Retrieval:  RetrievalConfig{DefaultMode: "semantic", TopK: 10},
			Validation: ValidationConfig{OnUnknownField: "warn", OnMalformed: "error"},
		}
	}

	// Without any of the optional fields.
	require.NoError(t, validateConfig(base()))

	// chain is a valid default mode.
	cfg := base()
	cfg.Retrieval.DefaultMode = string(RetrieveModeChain)
	require.NoError(t, validateConfig(cfg))

	// Rerank weight sum bound.
	cfg = base()
	cfg.Retrieval.ConfidenceWeight = 1.2
	cfg.Retrieval.ImportanceWeight = 0.5
	cfg.Retrieval.RecencyWeight = 0.4
	assert.Error(t, validateConfig(cfg), "weight sum ≥ 2 must fail validation")

	// Bad half-life string fails loudly.
	cfg = base()
	cfg.Retrieval.RecencyHalfLife = "ninety days"
	assert.Error(t, validateConfig(cfg))

	// mmr_lambda bounded.
	cfg = base()
	cfg.Retrieval.MMRLambda = 1.5
	assert.Error(t, validateConfig(cfg))
}

// ---- limits and broken providers ----

// TestLexical_UnlimitedTopK: topK <= 0 means unlimited on the lexical leg too
// (LIMIT 0 would return nothing and strip hybrid of its lexical leg).
func TestLexical_UnlimitedTopK(t *testing.T) {
	s := newTestStore(t)
	emb := newFakeEmbedder(testDim)
	ctx := context.Background()
	ingestFixture(t, s, emb, baseFM("mem_l1"), "shared token alpha body one")
	ingestFixture(t, s, emb, baseFM("mem_l2"), "shared token alpha body two")

	out, err := s.Lexical(ctx, "alpha", Filter{}, 0)
	require.NoError(t, err)
	assert.Len(t, out, 2, "topK<=0 must return ALL lexical matches, not none")
}

// shortEmbedder violates the EmbedDocuments contract (fewer vectors than
// texts) to prove ingest fails loudly instead of panicking.
type shortEmbedder struct{ dim int }

func (s *shortEmbedder) Dimensions() int { return s.dim }
func (s *shortEmbedder) EmbedDocuments(context.Context, []string) ([][]float32, error) {
	return [][]float32{}, nil // always short
}
func (s *shortEmbedder) EmbedQuery(context.Context, string) ([]float32, error) {
	return make([]float32, s.dim), nil
}

func TestIngest_ShortEmbedResponseFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	store := newTestStoreIn(t, dir)
	ing := NewIngester(store, &shortEmbedder{dim: testDim}, testChunkCfg(), testEmbedCfg())
	writeMemo(t, dir, "a.memo.md", memoContent("mem_a", "## A\nalpha content long enough to chunk"))

	_, err := ing.SyncFolder(context.Background(), dir, false)
	require.Error(t, err, "a provider contract violation must fail the run, not panic or go pending")
}
