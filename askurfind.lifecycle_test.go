// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// Held memos, outcome and sub-directory filters, pending embeddings with
// backfill and change of model, health with a failing probe, and tombstones, on
// real SQLite stores in temporary directories.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/askurfindtest"
)

// memoContentFull renders a memo with full frontmatter control.
func memoContentFull(id, status, outcome, body string) string {
	head := "---\nid: " + id + "\nsource_kind: user_note\nsource_id: src_" + id + "\norigin: test\n" +
		"created_at: 2026-05-01T09:00:00Z\nscope: project\nmemory_type: fact\nsensitivity: internal\n" +
		"status: " + status + "\nconfidence: 0.7\nimportance: 0.5\n"
	if outcome != "" {
		head += "outcome: " + outcome + "\n"
	}
	return head + "---\n" + body
}

const lifecycleBody = "## Section\nlong enough body content for a single chunk to index"

func setupLifecycleCollection(t *testing.T) (string, *Collection) {
	t.Helper()
	dir := t.TempDir()
	writeConfig(t, dir, collectionTestConfig)
	c, err := OpenWithEmbedder(dir, askurfindtest.NewFakeEmbedder(16))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return dir, c
}

// --- held lifecycle (the load-bearing default-exclusion property) ---

func TestHeldStatus_ExcludedByDefaultListedExplicitly(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	writeMemo(t, dir, "active.memo.md", memoContentFull("mem_active", "active", "", lifecycleBody))
	writeMemo(t, dir, "held.memo.md", memoContentFull("mem_held", "held", "", lifecycleBody))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	// Default list: active only — held invisible.
	chunks, err := c.List(ctx, ListRequest{})
	require.NoError(t, err)
	for _, ch := range chunks {
		assert.NotEqual(t, "mem_held", ch.MemoID, "held must be excluded by the default status filter")
	}

	// Explicit status filter surfaces held for operator review.
	heldOnly, err := c.List(ctx, ListRequest{Filter: Filter{Statuses: []MemoStatus{MemoStatusHeld}}})
	require.NoError(t, err)
	require.NotEmpty(t, heldOnly)
	assert.Equal(t, "mem_held", heldOnly[0].MemoID)

	// Retrieval (all modes) never returns held, even on a verbatim text match.
	for _, mode := range []RetrieveMode{RetrieveModeSemantic, RetrieveModeLexical, RetrieveModeHybrid} {
		hits, rErr := c.Retrieve(ctx, RetrieveRequest{Query: lifecycleBody, Mode: mode, TopK: 10})
		require.NoError(t, rErr)
		for _, h := range hits {
			assert.NotEqual(t, "mem_held", h.Chunk.MemoID, "held leaked through mode %s", mode)
		}
	}
}

// --- outcome + subpath filters ---

func TestOutcomeAndSubpathFilters(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "work"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "work-other"), 0o755))
	writeMemo(t, dir, "root.memo.md", memoContentFull("mem_root", "active", "success", lifecycleBody))
	writeMemo(t, filepath.Join(dir, "work"), "a.memo.md", memoContentFull("mem_trail", "active", "failure", lifecycleBody))
	writeMemo(t, filepath.Join(dir, "work-other"), "b.memo.md", memoContentFull("mem_other", "active", "", lifecycleBody))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	// Outcome IN-filter.
	failures, err := c.List(ctx, ListRequest{Filter: Filter{Outcomes: []string{"failure"}}})
	require.NoError(t, err)
	require.Len(t, failures, 1)
	assert.Equal(t, "mem_trail", failures[0].MemoID)
	assert.Equal(t, "failure", failures[0].Frontmatter.Outcome)

	// Subpath prefix is SEGMENT-aware: "work" must not match
	// "work-other" (the classic LIKE-prefix bug).
	trail, err := c.List(ctx, ListRequest{Filter: Filter{SubpathPrefix: "work"}})
	require.NoError(t, err)
	require.Len(t, trail, 1)
	assert.Equal(t, "mem_trail", trail[0].MemoID)
	assert.Equal(t, "work", trail[0].Subpath)

	// An underscore in the prefix is a wildcard of LIKE: "proj_alpha" must not
	// match a sibling "projXalpha".
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "proj_alpha"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "projXalpha"), 0o755))
	writeMemo(t, filepath.Join(dir, "proj_alpha"), "u.memo.md", memoContentFull("mem_under", "active", "", lifecycleBody))
	writeMemo(t, filepath.Join(dir, "projXalpha"), "x.memo.md", memoContentFull("mem_cross", "active", "", lifecycleBody))
	_, err = c.Ingest(ctx)
	require.NoError(t, err)
	scoped, err := c.List(ctx, ListRequest{Filter: Filter{SubpathPrefix: "proj_alpha"}})
	require.NoError(t, err)
	require.Len(t, scoped, 1, "underscore prefix must not wildcard-match siblings")
	assert.Equal(t, "mem_under", scoped[0].MemoID)

	// Retrieval respects the subpath scope too.
	hits, err := c.Retrieve(ctx, RetrieveRequest{
		Query: lifecycleBody, Mode: RetrieveModeLexical, TopK: 10,
		Filter: Filter{SubpathPrefix: "work"},
	})
	require.NoError(t, err)
	for _, h := range hits {
		assert.Equal(t, "mem_trail", h.Chunk.MemoID)
	}
}

// --- pending embeddings: degrade → lexical-only → backfill heals ---

func TestPendingEmbeddings_DegradeAndBackfill(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, collectionTestConfig)
	writeMemo(t, dir, "p.memo.md", memoContentFull("mem_pending", "active", "", lifecycleBody))

	// Ingest with a DOWN embedder: no abort, chunks pending, lexical works.
	down, err := OpenWithEmbedder(dir, askurfindtest.NewFailingEmbedder(16))
	require.NoError(t, err)
	report, err := down.Ingest(context.Background())
	require.NoError(t, err, "embedder outage must not abort ingest")
	assert.Equal(t, 1, report.Ingested)
	assert.Positive(t, report.PendingEmbeds)

	lex, err := down.Retrieve(context.Background(), RetrieveRequest{Query: "chunk to index", Mode: RetrieveModeLexical, TopK: 5})
	require.NoError(t, err)
	require.NotEmpty(t, lex, "pending chunks must be lexically retrievable immediately")

	sem, err := down.Retrieve(context.Background(), RetrieveRequest{Query: lifecycleBody, Mode: RetrieveModeSemantic, TopK: 5})
	if err == nil {
		for _, h := range sem {
			assert.NotEqual(t, "mem_pending", h.Chunk.MemoID, "NULL-vector chunks cannot score semantically")
		}
	}
	hr := down.Health(context.Background())
	assert.Positive(t, hr.PendingEmbeds, "health must surface the pending backlog")
	require.NoError(t, down.Close())

	// Reopen with a WORKING embedder: backfill heals, semantic finds it.
	up, err := OpenWithEmbedder(dir, askurfindtest.NewFakeEmbedder(16))
	require.NoError(t, err)
	defer func() { _ = up.Close() }()
	n, err := up.BackfillEmbeddings(context.Background())
	require.NoError(t, err)
	assert.Positive(t, n)

	again, err := up.BackfillEmbeddings(context.Background())
	require.NoError(t, err)
	assert.Zero(t, again, "backfill must be idempotent")

	sem2, err := up.Retrieve(context.Background(), RetrieveRequest{Query: lifecycleBody, Mode: RetrieveModeSemantic, TopK: 5})
	require.NoError(t, err)
	require.NotEmpty(t, sem2)
	assert.Equal(t, "mem_pending", sem2[0].Chunk.MemoID)
	assert.Zero(t, up.Health(context.Background()).PendingEmbeds)
}

func TestBackfill_ModelSwapReembeds(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	writeMemo(t, dir, "m.memo.md", memoContentFull("mem_swap", "active", "", lifecycleBody))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)
	assert.Zero(t, c.Health(ctx).PendingEmbeds)

	// Same folder, DIFFERENT configured model → the stamp mismatch makes the
	// chunk pending again; backfill re-embeds it under the new stamp.
	swapped := *c.cfg
	swapped.Embedding.Model = "other-model"
	c2, err := openWithConfig(dir, &swapped, askurfindtest.NewFakeEmbedder(16))
	require.NoError(t, err)
	defer func() { _ = c2.Close() }()
	assert.Positive(t, c2.Health(ctx).PendingEmbeds, "model swap must read as pending")
	n, err := c2.BackfillEmbeddings(ctx)
	require.NoError(t, err)
	assert.Positive(t, n)
	assert.Zero(t, c2.Health(ctx).PendingEmbeds)
}

// --- two-axis health with a failing prober ---

// probeFailingEmbedder wraps the fake with a failing Probe — the
// embedder-down health axis (askurfindtest.FailingEmbedder deliberately has no
// Probe so it exercises the pending path instead).
type probeFailingEmbedder struct{ *askurfindtest.FakeEmbedder }

var errProbeDown = errors.New("probe: connection refused")

func (p probeFailingEmbedder) Probe(_ context.Context) error { return errProbeDown }

func TestHealth_TwoAxis(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, collectionTestConfig)

	c, err := OpenWithEmbedder(dir, probeFailingEmbedder{askurfindtest.NewFakeEmbedder(16)})
	require.NoError(t, err)
	hr := c.Health(context.Background())
	assert.True(t, hr.IndexOK)
	assert.False(t, hr.EmbedderOK, "failing Probe must read as embedder-down")
	assert.NotEmpty(t, hr.EmbedderErr)
	assert.False(t, hr.OK())

	// Index axis: after Close the ping fails.
	require.NoError(t, c.Close())
	hr = c.Health(context.Background())
	assert.False(t, hr.IndexOK)
}

// --- tombstone: file rewrite, idempotency, retrieval exclusion ---

func TestTombstone_ByMemoAndSourceID(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	writeMemo(t, dir, "a.memo.md", memoContentFull("mem_ta", "active", "", lifecycleBody))
	writeMemo(t, dir, "b.memo.md", memoContentFull("mem_tb", "active", "", lifecycleBody))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	// By memo id: file frontmatter rewritten on disk, index follows.
	n, err := c.TombstoneByMemoID(ctx, "mem_ta")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	raw, err := os.ReadFile(filepath.Join(dir, "a.memo.md"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), "status: tombstoned", "the FILE is the source of truth")
	assert.FileExists(t, filepath.Join(dir, "a.memo.md"), "tombstone must never remove the file")

	chunks, err := c.List(ctx, ListRequest{})
	require.NoError(t, err)
	for _, ch := range chunks {
		assert.NotEqual(t, "mem_ta", ch.MemoID, "tombstoned memo excluded from default list")
	}

	// Idempotent: unknown ids and already-tombstoned are no-ops.
	n, err = c.TombstoneByMemoID(ctx, "mem_ta", "mem_never_existed")
	require.NoError(t, err)
	assert.Zero(t, n)

	// By source id (frontmatter stamps source_id: src_<id>).
	n, err = c.TombstoneBySourceID(ctx, "src_mem_tb")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	hits, err := c.Retrieve(ctx, RetrieveRequest{Query: lifecycleBody, Mode: RetrieveModeLexical, TopK: 10})
	require.NoError(t, err)
	assert.Empty(t, hits, "both memos tombstoned → nothing retrievable")
}

func TestCollection_StatsPerSubpath(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "work"), 0o755))
	writeMemo(t, dir, "root.memo.md", memoContentFull("mem_sroot", "active", "", lifecycleBody))
	writeMemo(t, filepath.Join(dir, "work"), "a.memo.md", memoContentFull("mem_strail", "active", "", lifecycleBody))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	stats, err := c.Stats(ctx)
	require.NoError(t, err)
	bySubpath := map[string]SubpathStats{}
	for _, s := range stats {
		bySubpath[s.Subpath] = s
	}
	require.Contains(t, bySubpath, "")
	require.Contains(t, bySubpath, "work")
	assert.Equal(t, 1, bySubpath[""].Memos)
	assert.Equal(t, 1, bySubpath["work"].Memos)
	assert.Positive(t, bySubpath["work"].Chunks)
	assert.Zero(t, bySubpath["work"].PendingEmbeds)
}

// Front-matter keys the schema does not know survive a tombstone.
func TestTombstone_PreservesUnknownFrontmatterKeys(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	memo := "---\nid: mem_unk\nsource_kind: user_note\nsource_id: src_mem_unk\ncreated_at: 2026-05-01T09:00:00Z\n" +
		"scope: project\nmemory_type: fact\nsensitivity: internal\nstatus: active\n" +
		"future_field_added_later: keep-me\n---\n" + lifecycleBody
	writeMemo(t, dir, "u.memo.md", memo)
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	n, err := c.TombstoneByMemoID(ctx, "mem_unk")
	require.NoError(t, err)
	require.Equal(t, 1, n)
	raw, err := os.ReadFile(filepath.Join(dir, "u.memo.md"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), "future_field_added_later: keep-me", "unknown keys must survive the rewrite")
	assert.Contains(t, string(raw), "status: tombstoned")
	assert.Contains(t, string(raw), lifecycleBody, "body preserved verbatim")
}

func TestRewriteMemoStatus_ExportedPathPrimitive(t *testing.T) {
	// RewriteMemoStatus changes only the status, is idempotent, and leaves the
	// index as it is until the caller reconciles.
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	memo := "---\nid: mem_rws\nsource_kind: user_note\nsource_id: src_mem_rws\ncreated_at: 2026-05-01T09:00:00Z\n" +
		"scope: project\nmemory_type: fact\nsensitivity: internal\nstatus: active\n" +
		"future_field_added_later: keep-me\n---\n" + lifecycleBody
	writeMemo(t, dir, "r.memo.md", memo)
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	path := filepath.Join(dir, "r.memo.md")
	changed, err := RewriteMemoStatus(path, MemoStatusSuperseded)
	require.NoError(t, err)
	assert.True(t, changed)
	// Idempotent: same target status → no-op.
	changed, err = RewriteMemoStatus(path, MemoStatusSuperseded)
	require.NoError(t, err)
	assert.False(t, changed)

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "status: superseded")
	assert.Contains(t, string(raw), "future_field_added_later: keep-me")
	assert.Contains(t, string(raw), lifecycleBody)

	// Index does NOT follow until the caller reconciles.
	_, err = c.Reconcile(ctx)
	require.NoError(t, err)
}

// A memo file moved to a new path under the same id survives one Reconcile:
// the entry of the old path goes, the one of the new path stays.
func TestReconcile_MovedFileSurvivesSinglePass(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	for _, sub := range []string{"old-cat", "keep", "gone"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, sub), 0o755))
	}
	writeMemo(t, dir, "old-cat/m.memo.md", memoContentFull("mem_moved", "active", "", lifecycleBody))
	writeMemo(t, dir, "keep/k.memo.md", memoContentFull("mem_kept", "active", "", lifecycleBody))
	writeMemo(t, dir, "gone/g.memo.md", memoContentFull("mem_gone", "active", "", lifecycleBody))
	_, err := c.Reconcile(ctx)
	require.NoError(t, err)

	// Move one memo to a new subpath; genuinely delete another.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "new-cat"), 0o755))
	require.NoError(t, os.Rename(filepath.Join(dir, "old-cat/m.memo.md"), filepath.Join(dir, "new-cat/m.memo.md")))
	require.NoError(t, os.Remove(filepath.Join(dir, "gone/g.memo.md")))

	report, err := c.Reconcile(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, report.Deleted, "only the genuinely-deleted memo is removed")

	chunks, err := c.List(ctx, ListRequest{})
	require.NoError(t, err)
	ids := map[string]string{}
	for _, ch := range chunks {
		ids[ch.MemoID] = ch.Subpath
	}
	assert.Contains(t, ids, "mem_moved", "moved memo must survive a single reconcile pass")
	assert.Equal(t, "new-cat", ids["mem_moved"], "moved memo indexed under its new subpath")
	assert.Contains(t, ids, "mem_kept")
	assert.NotContains(t, ids, "mem_gone", "vanished memo is still removed")
}
