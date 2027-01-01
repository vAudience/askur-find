// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// What the engine reads and writes in a folder that somebody else may have made.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/askurfindtest"
)

// A memo or log that is a link, or no file at all, is not read and is reported.
func TestLinksAreReportedAndNotRead(t *testing.T) {
	outside := t.TempDir()
	secret := writeMemo(t, outside, "secret.memo.md", memoContent("mem_secret", "## Secret\nhush hush outside the folder"))
	log := filepath.Join(outside, "secret.jsonl")
	require.NoError(t, os.WriteFile(log, []byte(eventLineJSONText("evt_secret", "2026-10-26T10:00:00Z", "owner", "hush")), filePerm))

	dir := eventsFolder(t, eventsTestConfig)
	writeMemo(t, dir, "own.memo.md", memoContent("mem_own", "## Own\na note that is really in the folder"))
	require.NoError(t, os.Symlink(secret, filepath.Join(dir, "a.memo.md")))
	require.NoError(t, os.Symlink(log, filepath.Join(dir, "a.jsonl")))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "pipe.memo.md"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "sub")))
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))

	done := make(chan struct{})
	go func() {
		defer close(done)
		rep, err := c.Ingest(context.Background())
		if !assert.NoError(t, err) {
			return
		}
		assert.Equal(t, 1, rep.Ingested)
		assert.Zero(t, rep.Events.Ingested)
		var said []string
		for _, iss := range rep.Issues {
			said = append(said, filepath.Base(iss.Path)+": "+iss.Detail)
		}
		assert.ElementsMatch(t, []string{"a.memo.md: " + errIsLink.Error(), "pipe.memo.md: " + errNotRegular.Error(), "a.jsonl: " + errIsLink.Error()}, said)
		for _, p := range []string{"a.memo.md", "sub/secret.memo.md", "pipe.memo.md"} {
			_, err := c.IngestFile(context.Background(), filepath.Join(dir, p))
			assert.Error(t, err, p)
		}
		for _, p := range []string{"a.jsonl", "sub/secret.jsonl"} {
			_, err := c.IngestEventFile(context.Background(), filepath.Join(dir, p))
			assert.Error(t, err, p)
		}
		rep, err = ValidateFolder(dir)
		if assert.NoError(t, err) {
			assert.Len(t, rep.Issues, 2)
		}
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("it waits for the pipe")
	}
	assert.Equal(t, []string{"mem_own"}, listEventIDs(t, c, Filter{DocKinds: []DocKind{DocKindMemo, DocKindEvent}}))
	_, _, err := ParseMemoFile(filepath.Join(dir, "a.memo.md"))
	assert.ErrorIs(t, err, errIsLink)
}

// A name that only begins with two dots is inside the folder.
func TestDotsInNamesAreNotOutside(t *testing.T) {
	dir := eventsFolder(t, eventsTestConfig)
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	path := writeMemo(t, dir, "..odd.memo.md", memoContent("mem_odd", "## Odd\na note with an odd name"))
	_, err := c.IngestFile(context.Background(), path)
	assert.NoError(t, err)
}

// The index holds the text of all memos: only its owner can read it, and it is
// not written through a link.
func TestIndexFileIsOwn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a?b#c%41")
	require.NoError(t, os.Mkdir(dir, 0o755))
	path := filepath.Join(dir, indexDBFilename)
	mode := func(p string) os.FileMode {
		info, err := os.Stat(p)
		require.NoError(t, err)
		return info.Mode().Perm()
	}
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	s, err := OpenStore(dir, testDim)
	require.NoError(t, err)
	for _, side := range []string{"", "-wal", "-shm"} {
		assert.Equal(t, os.FileMode(0o600), mode(path+side), side)
	}
	require.NoError(t, s.Close())
	// One that was made readable before is tightened.
	require.NoError(t, os.Chmod(path, 0o644))
	s, err = OpenStore(dir, testDim)
	require.NoError(t, err)
	require.NoError(t, s.Close())
	assert.Equal(t, os.FileMode(0o600), mode(path))

	other := t.TempDir()
	require.NoError(t, os.Symlink(path, filepath.Join(other, indexDBFilename)))
	_, err = OpenStore(other, testDim)
	assert.ErrorContains(t, err, "index store")
	require.NoError(t, os.Remove(filepath.Join(other, indexDBFilename)))
	gone := filepath.Join(t.TempDir(), "gone")
	require.NoError(t, os.Symlink(gone, filepath.Join(other, indexDBFilename+"-wal")))
	_, err = OpenStore(other, testDim)
	assert.Error(t, err)
	assert.NoFileExists(t, gone)
}

func TestInitWritesItsOwnFileOnly(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	dir := filepath.Join(t.TempDir(), "new")
	path, err := InitFolder(dir, false)
	require.NoError(t, err)
	for p, want := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
		info, err := os.Stat(p)
		require.NoError(t, err)
		assert.Equal(t, want, info.Mode().Perm(), p)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(victim, []byte("mine"), filePerm))
	for _, target := range []string{victim, victim + "-gone"} {
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.Symlink(target, path))
		for _, force := range []bool{false, true} {
			_, err = InitFolder(dir, force)
			assert.Error(t, err)
		}
	}
	data, err := os.ReadFile(victim)
	require.NoError(t, err)
	assert.Equal(t, "mine", string(data))
	assert.NoFileExists(t, victim+"-gone")
}

// Changing a memo's status keeps who can read it.
func TestStatusChangeKeepsPermissions(t *testing.T) {
	dir := t.TempDir()
	for _, mode := range []os.FileMode{0o600, 0o640, 0o644} {
		path := writeMemo(t, dir, "m.memo.md", memoContent("mem_m", "## M\nbody"))
		require.NoError(t, os.Chmod(path, mode))
		changed, err := RewriteMemoStatus(path, MemoStatusTombstoned)
		require.NoError(t, err)
		require.True(t, changed)
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, mode, info.Mode().Perm())
		require.NoError(t, os.Remove(path))
	}
	target := writeMemo(t, t.TempDir(), "t.memo.md", memoContent("mem_t", "## T\nbody"))
	link := filepath.Join(dir, "l.memo.md")
	require.NoError(t, os.Symlink(target, link))
	_, err := RewriteMemoStatus(link, MemoStatusTombstoned)
	assert.ErrorIs(t, err, errIsLink)
	info, err := os.Lstat(link)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink)
}

// An index that came with a folder cannot name files elsewhere.
func TestTombstoneStaysInTheFolder(t *testing.T) {
	outside := writeMemo(t, t.TempDir(), "o.memo.md", memoContent("mem_o", "## O\nbody"))
	dir := setupCollectionFolder(t)
	c := openTestCollection(t, dir)
	ctx := context.Background()
	_, err := c.Ingest(ctx)
	require.NoError(t, err)
	chunks, err := c.List(ctx, ListRequest{})
	require.NoError(t, err)
	_, err = c.store.db.Exec(`UPDATE memos SET path = ? WHERE memo_id = ?`, outside, chunks[0].MemoID)
	require.NoError(t, err)
	_, err = c.TombstoneByMemoID(ctx, chunks[0].MemoID)
	assert.Error(t, err)
	data, err := os.ReadFile(outside)
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(data), "status: active"))
}
