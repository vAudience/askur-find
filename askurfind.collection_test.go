// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// The Collection facade: open and close, ingest and reconcile, defaults of
// retrieve and list, validate, and InitFolder on an existing config.

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/askurfindtest"
)

const collectionTestConfig = `version: 1
collection: {name: "t", short_code: "t"}
embedding: {provider: "vllm", model: "m", dimensions: 16, base_url: "http://127.0.0.1:8000/v1", api_key: "unused-in-tests"}
chunking: {strategy: "markdown_heading", heading_levels: 3, max_chunk_chars: 2000, min_chunk_chars: 40, overlap_chars: 0}
retrieval: {default_mode: "semantic", top_k: 3, confidence_weight: 0.3, importance_weight: 0.3}
validation: {on_unknown_field: "warn", on_malformed: "error"}
`

func setupCollectionFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeConfig(t, dir, collectionTestConfig)
	writeMemo(t, dir, "coffee.memo.md",
		memoContent("mem_coffee", "## Beverage\ndouble espresso every morning before standup"))
	writeMemo(t, dir, "deploy.memo.md",
		memoContent("mem_deploy", "## Rollback\nrevert a broken release by pinning the previous tag"))
	return dir
}

func openTestCollection(t *testing.T, dir string) *Collection {
	t.Helper()
	c, err := OpenWithEmbedder(dir, askurfindtest.NewFakeEmbedder(16))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestCollection_OpenIngestRetrieveClose(t *testing.T) {
	dir := setupCollectionFolder(t)
	c := openTestCollection(t, dir)
	assert.Equal(t, dir, c.Folder())
	require.NotNil(t, c.Config())

	report, err := c.Ingest(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, report.Ingested)

	// Zero-value Mode/TopK fall back to the config's retrieval defaults —
	// the identical text scores cosine 1.0 under the deterministic fake.
	hits, err := c.Retrieve(context.Background(), RetrieveRequest{
		Query: "double espresso every morning before standup",
	})
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	assert.Equal(t, "mem_coffee", hits[0].Chunk.MemoID)
	assert.LessOrEqual(t, len(hits), 3, "config top_k=3 must cap results")
}

func TestCollection_ReconcileDropsVanished(t *testing.T) {
	dir := setupCollectionFolder(t)
	c := openTestCollection(t, dir)
	_, err := c.Ingest(context.Background())
	require.NoError(t, err)

	require.NoError(t, os.Remove(filepath.Join(dir, "deploy.memo.md")))
	report, err := c.Reconcile(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, report.Deleted, "reconcile must drop the vanished memo")

	chunks, err := c.List(context.Background(), ListRequest{})
	require.NoError(t, err)
	for _, ch := range chunks {
		assert.NotEqual(t, "mem_deploy", ch.MemoID)
	}
}

func TestCollection_ListLimitSemantics(t *testing.T) {
	dir := setupCollectionFolder(t)
	c := openTestCollection(t, dir)
	_, err := c.Ingest(context.Background())
	require.NoError(t, err)

	// Limit unset (0) → DefaultListLimit applies (results well under it here).
	chunks, err := c.List(context.Background(), ListRequest{})
	require.NoError(t, err)
	assert.NotEmpty(t, chunks)

	// Explicit positive limit caps.
	capped, err := c.List(context.Background(), ListRequest{Limit: 1})
	require.NoError(t, err)
	assert.Len(t, capped, 1)

	// Negative limit = unlimited.
	all, err := c.List(context.Background(), ListRequest{Limit: -1})
	require.NoError(t, err)
	assert.Greater(t, len(all), 1, "negative limit must return the full set")
	assert.GreaterOrEqual(t, len(all), len(chunks))
}

func TestCollection_Health(t *testing.T) {
	dir := setupCollectionFolder(t)
	c := openTestCollection(t, dir)
	rep := c.Health(context.Background())
	assert.True(t, rep.IndexOK)
	assert.True(t, rep.EmbedderOK, "a provider without Probe reads as up")
	assert.True(t, rep.OK())
	require.NoError(t, c.Close())
	rep = c.Health(context.Background())
	assert.False(t, rep.IndexOK, "index axis must fail after Close")
	assert.NotEmpty(t, rep.IndexErr)
	assert.False(t, rep.OK())
}

func TestCollection_Validate(t *testing.T) {
	dir := setupCollectionFolder(t)
	c := openTestCollection(t, dir)
	report, err := c.Validate()
	require.NoError(t, err)
	assert.False(t, report.HasIssues())

	writeMemo(t, dir, "bad.memo.md", "---\nid: wrongprefix\n---\nbody")
	report, err = c.Validate()
	require.NoError(t, err)
	assert.True(t, report.HasIssues(), "malformed memo must be reported, never dropped silently")
}

func TestOpen_MissingConfigFails(t *testing.T) {
	_, err := Open(t.TempDir())
	require.Error(t, err, "a folder without .askur-find.config is not a collection")
}

func TestInitFolder_CreateExistsForce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mem")
	path, err := InitFolder(dir, false)
	require.NoError(t, err)
	assert.FileExists(t, path)

	_, err = InitFolder(dir, false)
	require.Error(t, err, "existing config without force must refuse")

	_, err = InitFolder(dir, true)
	require.NoError(t, err, "force overwrites")
}

func TestCollection_IngestFile(t *testing.T) {
	dir := setupCollectionFolder(t)
	c := openTestCollection(t, dir)
	ctx := context.Background()

	path := writeMemo(t, dir, "single.memo.md",
		memoContent("mem_single", "## One\nsingle-file ingest without a folder walk"))
	rep, err := c.IngestFile(ctx, path)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Ingested)

	// Unchanged file skips (hash-gated, mirrors folder-sync semantics).
	rep, err = c.IngestFile(ctx, path)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Skipped)

	// Only the single file was indexed — the fixtures were not walked.
	chunks, err := c.List(ctx, ListRequest{Limit: -1})
	require.NoError(t, err)
	for _, ch := range chunks {
		assert.Equal(t, "mem_single", ch.MemoID)
	}

	// Outside-the-collection paths are refused.
	outside, err := askurfindtest.WriteMemo(t.TempDir(), "x.memo.md", memoContent("mem_out", "## X\nbody"))
	require.NoError(t, err)
	_, err = c.IngestFile(ctx, outside)
	require.Error(t, err)
}
