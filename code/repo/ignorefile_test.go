// SPDX-License-Identifier: AGPL-3.0-only

package repo

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/internal/names"
)

// The tool's own ignore file keeps its files out, with and without git.
func TestOwnIgnoreFile(t *testing.T) {
	for _, withGit := range []bool{true, false} {
		dir := t.TempDir()
		if withGit {
			gitRun(t, dir, "init", "-q")
		}
		for name, text := range map[string]string{names.IgnoreFile: "a.txt\n", "a.txt": "x\n", "b.txt": "x\n"} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
		}
		r, err := Open(context.Background(), dir, true)
		require.NoError(t, err)
		st, err := r.Scan(context.Background(), nil)
		require.NoError(t, err)
		require.NoError(t, r.Close())
		var paths []string
		for _, f := range st.Files {
			paths = append(paths, f.Path)
		}
		assert.NotContains(t, paths, "a.txt", "git: %v", withGit)
		assert.Contains(t, paths, "b.txt", "git: %v", withGit)
	}
}
