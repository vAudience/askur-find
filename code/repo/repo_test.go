// SPDX-License-Identifier: AGPL-3.0-only

package repo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

func scan(t *testing.T, dir string) (*Repo, *State, map[string]File) {
	t.Helper()
	r, err := Open(context.Background(), dir, true)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	st, err := r.Scan(context.Background(), nil)
	require.NoError(t, err)
	files := map[string]File{}
	for _, f := range st.Files {
		files[f.Path] = f
	}
	return r, st, files
}

// A repository's configuration names programs; scanning must start none.
func TestScanRunsNothingFromTheRepository(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	gitRun(t, dir, "init", "-q")
	write(t, dir, "a.go", "package a\n")
	write(t, dir, ".gitattributes", "*.go filter=evil diff=evil\n")
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-qm", "x")
	script := filepath.Join(dir, "evil.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch "+marker+"\ncat\n"), 0o755))
	for _, kv := range [][2]string{
		{"core.fsmonitor", script}, {"filter.evil.clean", script}, {"filter.evil.smudge", script},
		{"diff.evil.textconv", script}, {"log.showSignature", "true"}, {"gpg.program", script},
	} {
		gitRun(t, dir, "config", kv[0], kv[1])
	}
	for _, hook := range []string{"post-index-change", "fsmonitor-watchman"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "hooks", hook), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755))
	}
	write(t, dir, "a.go", "package a // changed\n")

	r, st, _ := scan(t, dir)
	_, err := r.ChangedSince(context.Background(), "HEAD")
	require.NoError(t, err)
	_, err = r.ChangedSince(context.Background(), "2020-01-01")
	require.NoError(t, err)

	assert.Contains(t, st.Differs, "a.go")
	assert.NoFileExists(t, marker)
}

func TestScanStaysInsideAndSkips(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "secret.txt", "outside\n")
	for name, isGit := range map[string]bool{"git": true, "plain": false} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if isGit {
				gitRun(t, dir, "init", "-q")
			}
			write(t, dir, ".gitignore", "ignored/\n*.log\n!keep.log\n")
			write(t, dir, "ignored/x.go", "package x\n")
			write(t, dir, "a.log", "x\n")
			write(t, dir, "keep.log", "x\n")
			write(t, dir, ".env", "TOKEN=abc\n")
			write(t, dir, "config/credentials.yaml", "password: abc\n")
			write(t, dir, "auth/credentials.go", "package auth\n")
			write(t, dir, "bin.dat", "a\x00b")
			write(t, dir, "big.txt", string(make([]byte, MaxFileBytes+1)))
			require.NoError(t, os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "link.txt")))
			require.NoError(t, os.Symlink(outside, filepath.Join(dir, "linkdir")))
			require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644))

			r, _, files := scan(t, dir)

			assert.NotContains(t, files, "ignored/x.go")
			assert.NotContains(t, files, "a.log")
			assert.Contains(t, files, "keep.log")
			assert.Equal(t, SkipSecret, files[".env"].Skip)
			assert.Equal(t, SkipSecret, files["config/credentials.yaml"].Skip)
			assert.Empty(t, files["auth/credentials.go"].Skip)
			assert.Equal(t, SkipBinary, files["bin.dat"].Skip)
			assert.Equal(t, SkipTooBig, files["big.txt"].Skip)
			assert.Equal(t, SkipLink, files["link.txt"].Skip)
			assert.NotContains(t, files, "linkdir/secret.txt")
			for _, p := range []string{"link.txt", "linkdir/secret.txt", "../secret.txt", filepath.Join(outside, "secret.txt"), "pipe"} {
				_, err := r.Read(p)
				assert.Error(t, err, p)
			}
		})
	}
}

// A tracked directory replaced by a link must not be read through.
func TestTrackedDirectoryReplacedByLink(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	gitRun(t, dir, "init", "-q")
	write(t, dir, "d/a.txt", "inside\n")
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-qm", "x")
	write(t, outside, "a.txt", "outside\n")
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "d")))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "d")))

	r, _, files := scan(t, dir)

	assert.NotContains(t, files, "d/a.txt")
	_, err := r.Read("d/a.txt")
	assert.Error(t, err)
}

func TestDiffersAndHashIsGitBlobName(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	write(t, dir, "same.txt", "same\n")
	write(t, dir, "gone.txt", "gone\n")
	write(t, dir, "edit.txt", "one\n")
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-qm", "x")
	require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
	write(t, dir, "edit.txt", "two\n")
	write(t, dir, "new.txt", "new\n")

	_, st, files := scan(t, dir)

	assert.Len(t, st.Commit, shortCommit)
	assert.Equal(t, []string{"edit.txt", "gone.txt", "new.txt"}, st.Differs)
	assert.Equal(t, gitRun(t, dir, "hash-object", "same.txt")[:40], files["same.txt"].Hash)
}

func TestSecretName(t *testing.T) {
	for _, p := range []string{".env", ".env.production", "a/id_rsa", "x/server.key", "c.pem", "secrets.yaml", ".netrc", ".creds"} {
		assert.True(t, SecretName(p), p)
	}
	for _, p := range []string{".env.example", "secrets.go", "credentials.py", "monkey.ts", "key.md", "environment.go"} {
		assert.False(t, SecretName(p), p)
	}
}
