// SPDX-License-Identifier: AGPL-3.0-only

package index

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/code/repo"
)

// What was parsed out of a file goes when the file is withheld, also when its
// content did not change (a new rule about secrets).
func TestWithheldFileLosesItsSymbols(t *testing.T) {
	ctx := context.Background()
	t.Setenv(EnvCacheDir, t.TempDir())
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nfunc Hush() {}\n"), 0o600))
	r, err := repo.Open(ctx, dir, true)
	require.NoError(t, err)
	defer func() { _ = r.Close() }()
	ix, err := Open(ctx, r)
	require.NoError(t, err)
	defer func() { _ = ix.Close() }()
	state, err := ix.Refresh(ctx, r)
	require.NoError(t, err)

	count := func() (n int) {
		require.NoError(t, ix.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM symbols) + (SELECT COUNT(*) FROM blobs)`).Scan(&n))
		return n
	}
	require.Positive(t, count())
	withheld := state.Files[0]
	withheld.Skip = repo.SkipSecret
	require.NoError(t, ix.store(ctx, nil, []repo.File{withheld}, nil, time.Now().UnixNano(), true))
	assert.Zero(t, count())
}

// Nothing of a file that is kept out from now on is left in any file of the
// index: no name, no text, no path, also not as known from a directory above.
func TestExcludedFileLeavesTheIndexFiles(t *testing.T) {
	ctx := context.Background()
	cache := t.TempDir()
	t.Setenv(EnvCacheDir, cache)
	dir := t.TempDir()
	git := exec.Command("git", "init", "-q", dir)
	require.NoError(t, git.Run())
	sub := filepath.Join(dir, "sub")
	require.NoError(t, os.Mkdir(sub, 0o700))
	for i := range 40 {
		require.NoError(t, os.WriteFile(filepath.Join(sub, fmt.Sprintf("other%d.go", i)),
			fmt.Appendf(nil, "package a\n\n// Other%d does things.\nfunc Other%d() {}\n", i, i), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(sub, "wombatfile.go"),
		[]byte("package a\n\n// WombatName keeps the quokkadoc.\nfunc WombatName(z numbatsig) {}\n"), 0o600))

	refresh := func(root string, more func(*Index)) {
		r, err := repo.Open(ctx, root, false)
		require.NoError(t, err)
		defer func() { _ = r.Close() }()
		ix, err := Open(ctx, r)
		require.NoError(t, err)
		// Left open until the end of the test, as by a server.
		t.Cleanup(func() { _ = ix.Close() })
		_, err = ix.Refresh(ctx, r)
		require.NoError(t, err)
		if more != nil {
			more(ix)
		}
	}
	remember := func(path string) func(*Index) {
		return func(ix *Index) {
			h := &Handle{Path: path, Name: "WombatName", Start: 4, End: 4}
			require.NoError(t, ix.SaveHandles(ctx, []*Handle{h}, func(h *Handle) []string { return []string{"h" + h.Path} }))
			require.NoError(t, ix.SavePage(ctx, "p"+path, "quokkadoc"))
		}
	}
	words := regexp.MustCompile(`(?i)wombat|quokka|numbat`)
	left := func() (found []string) {
		require.NoError(t, filepath.WalkDir(cache, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			for _, at := range words.FindAllIndex(data, 3) {
				found = append(found, fmt.Sprintf("%s: %q", filepath.Base(p), data[max(0, at[0]-40):min(len(data), at[1]+40)]))
			}
			return err
		}))
		return found
	}
	refresh(dir, remember("sub/wombatfile.go"))
	refresh(sub, remember("wombatfile.go"))
	require.NotEmpty(t, left())
	require.NoError(t, os.WriteFile(filepath.Join(sub, ".askur-findignore"), []byte("*file.go\n"), 0o600))
	refresh(sub, nil)
	assert.Empty(t, left())
}

// An index of another version would keep what is kept out from now on.
func TestIndexesOfOtherVersionsAreRemoved(t *testing.T) {
	ctx := context.Background()
	t.Setenv(EnvCacheDir, t.TempDir())
	r, err := repo.Open(ctx, t.TempDir(), true)
	require.NoError(t, err)
	defer func() { _ = r.Close() }()
	ix, err := Open(ctx, r)
	require.NoError(t, err)
	require.NoError(t, ix.Close())
	old := filepath.Join(ix.dir, "code-v3.db")
	for _, side := range []string{"", "-wal"} {
		require.NoError(t, os.WriteFile(old+side, []byte("x"), 0o600))
	}
	ix, err = Open(ctx, r)
	require.NoError(t, err)
	defer func() { _ = ix.Close() }()
	assert.NoFileExists(t, old)
	assert.NoFileExists(t, old+"-wal")
	assert.FileExists(t, filepath.Join(ix.dir, dbName))
}
