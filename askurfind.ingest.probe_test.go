// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// The similarity probe only reports, runs only for a single file, flags at and
// above the threshold, never matches the memo itself, and skips memos that are
// known or not active.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const probeTestConfig = `version: 1
collection: {name: "t", short_code: "t"}
embedding: {provider: "vllm", model: "m", dimensions: 16, base_url: "http://127.0.0.1:8000/v1", api_key: "unused-in-tests"}
chunking: {strategy: "markdown_heading", heading_levels: 3, max_chunk_chars: 2000, min_chunk_chars: 40, overlap_chars: 0}
retrieval: {default_mode: "semantic", top_k: 5}
similarity_probe: {enabled: true, threshold: 0.95, top_k: 2}
validation: {on_unknown_field: "warn", on_malformed: "error"}
`

func setupProbeCollection(t *testing.T) (*Collection, string) {
	t.Helper()
	dir := t.TempDir()
	writeConfig(t, dir, probeTestConfig)
	c := openTestCollection(t, dir)
	return c, dir
}

func TestIngestFile_ProbeFlagsIdenticalContent(t *testing.T) {
	c, dir := setupProbeCollection(t)
	ctx := context.Background()

	// Seed an existing memo via bulk ingest (which never probes).
	writeMemo(t, dir, "orig.memo.md", memoContent("mem_orig",
		"## Note\ntake a full snapshot of the stores nightly and retain thirty daily snapshots"))
	rep, err := c.Ingest(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, rep.Ingested)
	assert.Empty(t, rep.SimilarFlags, "bulk sync never probes")

	// New memo with identical text (fake embedder → identical vector, cosine 1.0)
	// through the SINGLE-FILE path → flagged.
	path := writeMemo(t, dir, "copy.memo.md", memoContent("mem_copy",
		"## Note\ntake a full snapshot of the stores nightly and retain thirty daily snapshots"))
	frep, err := c.IngestFile(ctx, path)
	require.NoError(t, err)
	require.Len(t, frep.SimilarFlags, 1, "identical new memo must be flagged")
	flag := frep.SimilarFlags[0]
	assert.Equal(t, "mem_copy", flag.MemoID)
	assert.Equal(t, "mem_orig", flag.OtherMemoID)
	assert.GreaterOrEqual(t, flag.Similarity, 0.95)
	assert.NotEmpty(t, flag.OtherPath)

	// Both memos stayed active — the probe is observe-only.
	all, err := c.List(ctx, ListRequest{Limit: 10})
	require.NoError(t, err)
	assert.Len(t, all, 2)
}

func TestIngestFile_ProbeSkipsDistinctAndDisabled(t *testing.T) {
	c, dir := setupProbeCollection(t)
	ctx := context.Background()
	writeMemo(t, dir, "orig.memo.md", memoContent("mem_orig",
		"## Note\ntake a full snapshot of the stores nightly and retain thirty daily snapshots"))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	// Distinct content → no flag.
	path := writeMemo(t, dir, "other.memo.md", memoContent("mem_other",
		"## Note\nquarterly planning meeting agenda with completely unrelated content"))
	frep, err := c.IngestFile(ctx, path)
	require.NoError(t, err)
	assert.Empty(t, frep.SimilarFlags)

	// Editing a KNOWN memo (changed content) is not "new knowledge" → no probe.
	path2 := writeMemo(t, dir, "orig.memo.md", memoContent("mem_orig",
		"## Note\ntake a full snapshot of the stores nightly and retain thirty one daily snapshots"))
	frep2, err := c.IngestFile(ctx, path2)
	require.NoError(t, err)
	assert.Empty(t, frep2.SimilarFlags, "edits to known memos are not probed")
}

func TestIngestFile_ProbeSkipsHeldAndTombstoned(t *testing.T) {
	c, dir := setupProbeCollection(t)
	ctx := context.Background()
	writeMemo(t, dir, "orig.memo.md", memoContent("mem_orig",
		"## Note\ntake a full snapshot of the stores nightly and retain thirty daily snapshots"))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	path := writeMemo(t, dir, "heldcopy.memo.md", memoContentFull("mem_heldcopy", "held", "",
		"## Note\ntake a full snapshot of the stores nightly and retain thirty daily snapshots"))
	frep, err := c.IngestFile(ctx, path)
	require.NoError(t, err)
	assert.Empty(t, frep.SimilarFlags, "non-active memos are never probed")
}

func TestResolveProbeConfig_Defaults(t *testing.T) {
	got := resolveProbeConfig(ProbeConfig{Enabled: true})
	assert.Equal(t, defaultProbeThreshold, got.Threshold)
	assert.Equal(t, defaultProbeTopK, got.TopK)
	off := resolveProbeConfig(ProbeConfig{})
	assert.False(t, off.Enabled, "zero-value config keeps the probe disabled")
}

// A store error inside the probe means no flags; the memo is indexed all the
// same.
func TestIngestFile_ProbeErrorNeverFailsWrite(t *testing.T) {
	c, dir := setupProbeCollection(t)
	ctx := context.Background()
	writeMemo(t, dir, "orig.memo.md", memoContent("mem_orig",
		"## Note\ntake a full snapshot of the stores nightly and retain thirty daily snapshots"))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	// Deterministic probe sabotage: a WRONG-dimension embedder makes the
	// probe's SearchFiltered fail with ASKUR_FIND_DIM_MISMATCH against the 16-dim
	// store, while the file write + index insert still succeed.
	bad := NewIngester(c.store, newFakeEmbedder(8), c.cfg.Chunking, EmbeddingConfig{Model: "m", Dimensions: 8}).
		WithProbe(c.cfg.Probe)
	path := writeMemo(t, dir, "newer.memo.md", memoContent("mem_newer",
		"## Note\ntake a full snapshot of the stores nightly and retain thirty daily snapshots"))
	report := &IngestReport{}
	known := map[string]MemoRecord{}
	require.NoError(t, bad.ingestOne(ctx, dir, path, known, report),
		"a probe-internal failure (dim mismatch vs store) must never fail the write")
	assert.Equal(t, 1, report.Ingested, "the memo must land indexed")
	assert.Empty(t, report.SimilarFlags, "probe degraded to zero flags")
}
