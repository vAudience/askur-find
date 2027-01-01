// SPDX-License-Identifier: AGPL-3.0-only

package search

// What one call holds in memory is bounded, and the answer says what was left out.

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/code/index"
)

// A kept line is a copy: it does not keep its file in memory.
func TestMatchedLinesDoNotHoldTheirFiles(t *testing.T) {
	files := map[string]string{}
	for i := range 60 {
		files["f"+itoa(i)+".txt"] = "needle " + itoa(i) + "\n" + strings.Repeat(strings.Repeat("x", 200)+"\n", 5000)
	}
	e := open(t, plain(t, files))
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	found, err := e.scan(context.Background(), &scope{}, []string{"needle"}, literalMatcher([]string{"needle"}, true))
	require.NoError(t, err)
	runtime.GC()
	runtime.ReadMemStats(&after)
	require.Len(t, found, 60)
	assert.Less(t, int64(after.HeapAlloc)-int64(before.HeapAlloc), int64(10<<20))
	runtime.KeepAlive(found)
}

// The places of one file that are ranked are bounded, and the answer says so.
func TestRepeatedTextIsNotAllRanked(t *testing.T) {
	e := open(t, plain(t, map[string]string{"a.txt": strings.Repeat("ab cd\n", (maxHeldFile+5)*windowLines)}))
	a := find(t, e, FindRequest{Query: "ab cd"})
	assert.Contains(t, a.Render(), "too much here to rank all of it")
	assert.NotEmpty(t, a.Entries)
}

// Copies of one file under many paths are not all listed.
func TestCopiesOfOneFileAreBounded(t *testing.T) {
	body := "package p\n" + strings.Repeat("func F() {}\n", 5000)
	files := map[string]string{}
	for i := range 121 {
		files["c"+itoa(100+i)+".go"] = body
	}
	e := open(t, plain(t, files))
	defs, cut, err := e.ix.All(context.Background(), nil)
	require.NoError(t, err)
	assert.True(t, cut)
	assert.Len(t, defs, 600_000)
	assert.Contains(t, mapped(t, e, ".").Render(), "too many definitions here")
	named, err := e.ix.Named(context.Background(), "F")
	require.NoError(t, err)
	assert.Len(t, named, index.MaxNamed)
	assert.Contains(t, find(t, e, FindRequest{Query: "F", Budget: 100}).Render(), "only the first 20000 definitions named F")
}

// Repositories inside the repository are named, with how to search them.
func TestNestedRepositoriesAreSaid(t *testing.T) {
	dir := fixture(t)
	for _, sub := range []string{"vendor/sub", "tools/own"} {
		write(t, dir, sub+"/in.txt", "wombat\n")
		gitRun(t, filepath.Join(dir, sub), "init", "-q")
		gitRun(t, filepath.Join(dir, sub), "add", "-A")
		gitRun(t, filepath.Join(dir, sub), "commit", "-qm", "x")
	}
	gitRun(t, dir, "add", "vendor/sub") // a submodule; tools/own stays untracked
	gitRun(t, dir, "update-index", "--add", "--cacheinfo", "160000,1111111111111111111111111111111111111111,gone")
	gitRun(t, dir, "commit", "-qm", "submodules")
	require.NoError(t, os.Mkdir(filepath.Join(dir, "gone"), 0o755))
	e := open(t, dir)
	for name, text := range map[string]string{
		"find": find(t, e, FindRequest{Query: "wombat"}).Render(),
		"map":  mapped(t, e, ".").Render(),
	} {
		assert.Contains(t, text, "2 nested repositories or submodules", name)
		assert.Contains(t, text, filepath.Join(e.Root(), "vendor/sub"), name)
		assert.Contains(t, text, filepath.Join(e.Root(), "tools/own"), name)
		assert.Contains(t, text, "--repo", name)
		assert.Contains(t, text, "1 submodules not checked out: gone", name)
	}
	// What the note says works.
	assert.NotEmpty(t, find(t, open(t, filepath.Join(dir, "vendor/sub")), FindRequest{Query: "wombat"}).Entries)
	assert.NotContains(t, find(t, open(t, fixture(t)), FindRequest{Query: "wombat"}).Render(), "nested")
}

// Directories beyond the depth limit are counted, not silently gone.
func TestTooDeepDirectoriesAreSaid(t *testing.T) {
	e := open(t, plain(t, map[string]string{strings.Repeat("d/", 80) + "f.txt": "wombat\n"}))
	assert.Contains(t, find(t, e, FindRequest{Query: "wombat"}).Render(), "1 directories nested too deeply")
}

// Damage that only a later read meets also ends in a rebuilt index.
func TestDamageBeyondTheSchemaIsRepaired(t *testing.T) {
	files := map[string]string{}
	for i := range 300 {
		files["f"+itoa(i)+".go"] = "package p\n\n// Fn" + itoa(i) + " does a thing.\nfunc Fn" + itoa(i) + "() {}\n"
	}
	dir := plain(t, files)
	open(t, dir)
	dbs, err := filepath.Glob(filepath.Join(os.Getenv(index.EnvCacheDir), "*", "code-v4.db"))
	require.NoError(t, err)
	require.Len(t, dbs, 1)
	ask := func(e *Engine) (*Answer, error) {
		return e.Find(context.Background(), FindRequest{Query: "Fn7"})
	}
	const page = 4096
	for _, first := range []int{2, 6, 20} {
		a, err := With(context.Background(), dir, true, ask)
		require.NoError(t, err)
		require.NotEmpty(t, a.Entries)
		for _, side := range []string{"-wal", "-shm"} {
			_ = os.Remove(dbs[0] + side)
		}
		b, err := os.ReadFile(dbs[0])
		require.NoError(t, err)
		for at := first * page; at+page <= len(b); at += page {
			_, _ = rand.Read(b[at : at+600])
		}
		require.NoError(t, os.WriteFile(dbs[0], b, 0o600))
		a, err = With(context.Background(), dir, true, ask)
		require.NoError(t, err, "pages from %d", first)
		require.NotEmpty(t, a.Entries)
		assert.Equal(t, "f7.go", a.Entries[0].Path)
	}
}

// An odd name is shown quoted in every answer, never silently repaired.
func TestOddNamesAreShownAsTheyAre(t *testing.T) {
	e := open(t, plain(t, map[string]string{"o\x01dd.go": "package p\n\nfunc Zed() {}\n"}))
	for _, text := range []string{find(t, e, FindRequest{Query: "Zed"}).Render(), mapped(t, e, ".").Render()} {
		assert.Contains(t, text, `"o\x01dd.go"`)
		assert.NotContains(t, text, "\x01")
	}
}
