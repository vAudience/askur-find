// SPDX-License-Identifier: AGPL-3.0-only

package names

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCacheDir(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", base)
	t.Setenv("HOME", base)
	t.Setenv(CacheDirEnv, "")
	user, err := os.UserCacheDir()
	require.NoError(t, err)
	d, err := CacheDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(user, Tool, "code"), d)

	t.Setenv(CacheDirEnv, "/elsewhere")
	d, err = CacheDir()
	require.NoError(t, err)
	assert.Equal(t, "/elsewhere", d)
}
