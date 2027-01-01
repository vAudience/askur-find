// SPDX-License-Identifier: AGPL-3.0-only

package repo

import (
	"context"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A listing that would fill memory ends with an error.
func TestGitOutputIsBounded(t *testing.T) {
	var b bounded
	_, err := b.Write(make([]byte, gitMaxOutput))
	require.NoError(t, err)
	_, err = b.Write([]byte("x"))
	assert.ErrorIs(t, err, errGitTooLarge)
}

// A pipe where git expects an ignore file does not hang the call.
func TestPipeAsIgnoreFileEnds(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, ".gitignore"), 0o600))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := Open(ctx, dir, true)
	require.NoError(t, err)
	defer func() { _ = r.Close() }()
	start := time.Now()
	_, err = r.Scan(ctx, nil)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), time.Minute)
	assert.False(t, strings.Contains(err.Error(), "\x00"))
}
