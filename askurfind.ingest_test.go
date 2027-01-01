// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func memoContent(id, body string) string {
	return "---\nid: " + id + "\nsource_kind: user_note\ncreated_at: 2026-05-01T09:00:00Z\n" +
		"scope: project\nmemory_type: fact\nsensitivity: internal\nstatus: active\n" +
		"confidence: 0.7\nimportance: 0.5\n---\n" + body
}

func TestSyncFolder_IngestSkipReconcileDelete(t *testing.T) {
	dir := t.TempDir()
	store := newTestStoreIn(t, dir)
	ing := NewIngester(store, newFakeEmbedder(testDim), testChunkCfg(), testEmbedCfg())
	ctx := context.Background()

	writeMemo(t, dir, "a.memo.md", memoContent("mem_a", "## A\nalpha content long enough to chunk"))
	writeMemo(t, dir, "b.memo.md", memoContent("mem_b", "## B\nbeta content long enough to chunk"))

	// First ingest: both new.
	rep, err := ing.SyncFolder(ctx, dir, false)
	require.NoError(t, err)
	assert.Equal(t, 2, rep.Ingested)
	assert.Equal(t, 0, rep.Skipped)

	// Second ingest: unchanged → both skipped.
	rep, err = ing.SyncFolder(ctx, dir, false)
	require.NoError(t, err)
	assert.Equal(t, 0, rep.Ingested)
	assert.Equal(t, 2, rep.Skipped)

	// Change one file → exactly one re-ingested.
	writeMemo(t, dir, "a.memo.md", memoContent("mem_a", "## A\nalpha content CHANGED and still long enough"))
	rep, err = ing.SyncFolder(ctx, dir, false)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Ingested)
	assert.Equal(t, 1, rep.Skipped)

	// Remove a file + reconcile → deleted.
	require.NoError(t, os.Remove(dir+"/b.memo.md"))
	rep, err = ing.SyncFolder(ctx, dir, true)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Deleted)

	ids, err := store.Candidates(ctx, Filter{})
	require.NoError(t, err)
	assert.NotEmpty(t, ids)
}

func TestSyncFolder_MalformedReported(t *testing.T) {
	dir := t.TempDir()
	store := newTestStoreIn(t, dir)
	ing := NewIngester(store, newFakeEmbedder(testDim), testChunkCfg(), testEmbedCfg())

	writeMemo(t, dir, "good.memo.md", memoContent("mem_good", "## Good\ncontent that is long enough"))
	writeMemo(t, dir, "bad.memo.md", "---\nid: bad_prefix\nscope: project\n---\nbody") // wrong id prefix + missing fields

	rep, err := ing.SyncFolder(context.Background(), dir, false)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Ingested, "good memo ingested")
	require.Len(t, rep.Issues, 1, "bad memo reported, not dropped silently")
	assert.Equal(t, dir+"/bad.memo.md", rep.Issues[0].Path)
}

func TestValidateFolder(t *testing.T) {
	dir := t.TempDir()
	writeMemo(t, dir, "ok.memo.md", memoContent("mem_ok", "## OK\nbody content"))
	writeMemo(t, dir, "bad.memo.md", "---\nid: nope\n---\nx")

	rep, err := ValidateFolder(dir)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Ingested) // valid count
	assert.Len(t, rep.Issues, 1)
}

func TestCollectMemoFiles_OnlyMemoSuffix(t *testing.T) {
	dir := t.TempDir()
	writeMemo(t, dir, "x.memo.md", "x")
	writeMemo(t, dir, "notes.md", "y") // not a .memo.md
	writeMemo(t, dir, "z.memo.md", "z")
	found, err := collectFiles(dir)
	require.NoError(t, err)
	assert.Len(t, found.memos, 2)
}
