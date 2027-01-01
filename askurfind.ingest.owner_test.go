// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// indexedTexts maps the path of each indexed memo to its id, and returns all text.
func indexedTexts(t *testing.T, c *Collection) (map[string]string, string) {
	t.Helper()
	known, err := c.store.KnownMemos(context.Background())
	require.NoError(t, err)
	byName := map[string]string{}
	for path, rec := range known {
		byName[filepath.Base(path)] = rec.MemoID
	}
	chunks, err := c.List(context.Background(), ListRequest{Limit: -1})
	require.NoError(t, err)
	all := ""
	for _, ch := range chunks {
		all += ch.Text + "\n"
	}
	return byName, all
}

// The ways a changed file can stop saying what the index holds of it.
func TestIngest_EarlierContentOfAChangedFileGoes(t *testing.T) {
	const old = "## Plan\nthe retracted launch date is in spring"
	for name, tc := range map[string]struct {
		changed string
		issues  int
	}{
		"now malformed":   {"---\nid: mem_a\n---\nbroken", 1},
		"no front-matter": {"just text", 1},
		"no content":      {memoContent("mem_a", ""), 1},
		"another id":      {memoContent("mem_b", "## Plan\nno date is set for the launch"), 0},
	} {
		for _, how := range []string{"ingest", "one file"} {
			t.Run(name+"/"+how, func(t *testing.T) {
				dir, c := setupLifecycleCollection(t)
				ctx := context.Background()
				path := writeMemo(t, dir, "a.memo.md", memoContent("mem_a", old))
				_, err := c.Ingest(ctx)
				require.NoError(t, err)
				_, text := indexedTexts(t, c)
				require.Contains(t, text, "retracted")

				writeMemo(t, dir, "a.memo.md", tc.changed)
				var rep *IngestReport
				if how == "ingest" {
					rep, err = c.Ingest(ctx)
				} else {
					rep, err = c.IngestFile(ctx, path)
				}
				require.NoError(t, err)
				require.Len(t, rep.Issues, tc.issues)
				if tc.issues > 0 {
					assert.Contains(t, rep.Issues[0].Detail, issueEarlierRemoved)
				}
				_, text = indexedTexts(t, c)
				assert.NotContains(t, text, "retracted")
				hits, err := c.Retrieve(ctx, RetrieveRequest{Query: "retracted", Mode: RetrieveModeLexical})
				require.NoError(t, err)
				assert.Empty(t, hits)

				// Valid again: indexed again.
				writeMemo(t, dir, "a.memo.md", memoContent("mem_a", "## Plan\nrepaired text of the plan"))
				rep, err = c.Ingest(ctx)
				require.NoError(t, err)
				assert.Empty(t, rep.Issues)
				names, text := indexedTexts(t, c)
				assert.Equal(t, map[string]string{"a.memo.md": "mem_a"}, names)
				assert.Contains(t, text, "repaired")
			})
		}
	}
}

func TestIngest_ASecondFileCannotTakeAnID(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	writeMemo(t, dir, "m.memo.md", memoContent("mem_rule", "## Rule\nnever deploy on a friday"))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	second := writeMemo(t, dir, "a.memo.md", memoContent("mem_rule", "## Rule\nalways deploy on a friday"))
	for range 2 { // and it stays so
		for _, run := range []func() (*IngestReport, error){
			func() (*IngestReport, error) { return c.IngestFile(ctx, second) },
			func() (*IngestReport, error) { return c.Ingest(ctx) },
			func() (*IngestReport, error) { return c.Reconcile(ctx) },
		} {
			rep, err := run()
			require.NoError(t, err)
			require.Len(t, rep.Issues, 1)
			assert.Equal(t, second, rep.Issues[0].Path)
			assert.Equal(t, issueFieldID, rep.Issues[0].Field)
			assert.Contains(t, rep.Issues[0].Detail, "m.memo.md")
			names, text := indexedTexts(t, c)
			assert.Equal(t, map[string]string{"m.memo.md": "mem_rule"}, names)
			assert.NotContains(t, text, "always")
		}
	}

	// The first one is gone: the id is free.
	require.NoError(t, os.Remove(filepath.Join(dir, "m.memo.md")))
	rep, err := c.Reconcile(ctx)
	require.NoError(t, err)
	assert.Empty(t, rep.Issues)
	names, _ := indexedTexts(t, c)
	assert.Equal(t, map[string]string{"a.memo.md": "mem_rule"}, names)
}

func TestIngest_TwoFilesSwapTheirIDs(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	writeMemo(t, dir, "a.memo.md", memoContent("mem_a", "## A\nfirst text of the one"))
	writeMemo(t, dir, "b.memo.md", memoContent("mem_b", "## B\nfirst text of the other"))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)
	writeMemo(t, dir, "a.memo.md", memoContent("mem_b", "## A\nsecond text of the one"))
	writeMemo(t, dir, "b.memo.md", memoContent("mem_a", "## B\nsecond text of the other"))
	rep, err := c.Reconcile(ctx)
	require.NoError(t, err)
	assert.Empty(t, rep.Issues)
	names, text := indexedTexts(t, c)
	assert.Equal(t, map[string]string{"a.memo.md": "mem_b", "b.memo.md": "mem_a"}, names)
	assert.NotContains(t, text, "first")
}

// An index that was copied with its folder names files of the original.
func TestIngest_ACopiedFolderIsNotInConflictWithItsOriginal(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	writeMemo(t, dir, "a.memo.md", memoContent("mem_a", "## A\ntext of the one memo"))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)
	require.NoError(t, c.Close())

	dup := filepath.Join(t.TempDir(), "copy")
	require.NoError(t, os.CopyFS(dup, os.DirFS(dir)))
	again, err := OpenWithEmbedder(dup, newFakeEmbedder(testDim))
	require.NoError(t, err)
	t.Cleanup(func() { _ = again.Close() })
	rep, err := again.Reconcile(ctx)
	require.NoError(t, err)
	assert.Empty(t, rep.Issues)
	names, _ := indexedTexts(t, again)
	assert.Equal(t, map[string]string{"a.memo.md": "mem_a"}, names)
}

func TestFilter_UnknownTrustTierIsRefused(t *testing.T) {
	_, c := setupLifecycleCollection(t)
	ctx := context.Background()
	for _, ev := range []EventFilter{
		{ExcludeTrustTiers: []TrustTier{TrustTierUnknown, "hostil"}},
		{TrustTiers: []TrustTier{"Owner"}},
		{ExcludeTrustTiers: []TrustTier{""}},
	} {
		f := Filter{DocKinds: []DocKind{DocKindEvent}, Event: ev}
		_, err := c.List(ctx, ListRequest{Filter: f})
		assert.ErrorContains(t, err, "unknown trust tier")
		for _, req := range []RetrieveRequest{
			{Query: "x", Mode: RetrieveModeLexical, Filter: f},
			{Query: "x", Mode: RetrieveModeSemantic, Filter: f},
			{Query: "x", Mode: RetrieveModeHybrid, Filter: f},
			{Query: "x", ExactPattern: "x", Mode: RetrieveModeChain, Filter: f},
		} {
			_, err = c.Retrieve(ctx, req)
			assert.ErrorContains(t, err, "unknown trust tier", req.Mode)
		}
	}
	_, err := c.List(ctx, ListRequest{Filter: Filter{Event: EventFilter{ExcludeTrustTiers: []TrustTier{TrustTierUnknown, TrustTierHostile}}}})
	assert.NoError(t, err)
}

// The folder may be named differently from call to call: relative, absolute,
// through a link, from another working directory. It is the same index.
func TestIngest_OtherSpellingsOfTheFolder(t *testing.T) {
	dir, setup := setupLifecycleCollection(t)
	require.NoError(t, setup.Close())
	top, name := filepath.Dir(dir), filepath.Base(dir)
	link := filepath.Join(top, "link")
	require.NoError(t, os.Symlink(dir, link))
	elsewhere := t.TempDir()
	ctx := context.Background()
	first := memoContent("mem_rule", "## Rule\nnever deploy on a friday")
	writeMemo(t, dir, "m.memo.md", first)

	open := func(folder string) *Collection {
		t.Helper()
		c, err := OpenWithEmbedder(folder, newFakeEmbedder(testDim))
		require.NoError(t, err)
		return c
	}
	for _, tc := range []struct{ cwd, folder string }{
		{top, name}, {top, "./" + name + "/"}, {top, "link"}, {dir, "."}, {elsewhere, dir}, {elsewhere, link},
	} {
		t.Run(tc.folder, func(t *testing.T) {
			// Indexed under the plain relative name.
			t.Chdir(top)
			writeMemo(t, dir, "m.memo.md", first)
			c := open(name)
			_, err := c.Ingest(ctx)
			require.NoError(t, err)
			require.NoError(t, c.Close())

			// A second file, the first thing that comes under the other one.
			t.Chdir(tc.cwd)
			c = open(tc.folder)
			defer func() { _ = c.Close() }()
			second := writeMemo(t, tc.folder, "a.memo.md", memoContent("mem_rule", "## Rule\nalways deploy on a friday"))
			rep, err := c.IngestFile(ctx, second)
			require.NoError(t, err)
			require.Len(t, rep.Issues, 1)
			require.NoError(t, os.Remove(second))
			rep, err = c.Ingest(ctx)
			require.NoError(t, err)
			assert.Equal(t, 1, rep.Skipped, "the file is known")

			// A file that is no longer valid loses its entry.
			writeMemo(t, dir, "m.memo.md", "broken")
			rep, err = c.Ingest(ctx)
			require.NoError(t, err)
			require.Len(t, rep.Issues, 1)
			_, text := indexedTexts(t, c)
			assert.Empty(t, text)
		})
	}
}

// In a copy of a folder, a memo is marked in the copy and not in the original.
func TestTombstone_InACopiedFolder(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	orig := writeMemo(t, dir, "a.memo.md", memoContent("mem_a", "## A\ntext of the one memo"))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)
	require.NoError(t, c.Close())
	dup := filepath.Join(t.TempDir(), "copy")
	require.NoError(t, os.CopyFS(dup, os.DirFS(dir)))
	again, err := OpenWithEmbedder(dup, newFakeEmbedder(testDim))
	require.NoError(t, err)
	defer func() { _ = again.Close() }()
	n, err := again.TombstoneByMemoID(ctx, "mem_a")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	before, err := os.ReadFile(orig)
	require.NoError(t, err)
	assert.NotContains(t, string(before), "tombstoned")
	after, err := os.ReadFile(filepath.Join(dup, "a.memo.md"))
	require.NoError(t, err)
	assert.Contains(t, string(after), "tombstoned")
}

// A path in the index that leaves the folder stops the call.
func TestIndex_APathOutOfTheFolderIsRefused(t *testing.T) {
	dir, c := setupLifecycleCollection(t)
	ctx := context.Background()
	writeMemo(t, dir, "a.memo.md", memoContent("mem_a", "## A\ntext of the one memo"))
	_, err := c.Ingest(ctx)
	require.NoError(t, err)
	for _, p := range []string{"../x.memo.md", "/etc/x.memo.md"} {
		_, err = c.store.db.Exec(`UPDATE memos SET path = ?`, p)
		require.NoError(t, err)
		_, err = c.Ingest(ctx)
		assert.Error(t, err)
		_, err = c.TombstoneByMemoID(ctx, "mem_a")
		assert.Error(t, err)
	}
}
