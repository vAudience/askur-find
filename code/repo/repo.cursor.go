// SPDX-License-Identifier: AGPL-3.0-only

package repo

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// maxWorkers bounds the goroutines that walk the tree at once.
const maxWorkers = 4

// Workers is how many goroutines a pass over the files uses.
func Workers() int { return min(maxWorkers, runtime.GOMAXPROCS(0)) }

// Cursor reads files of one Repo and keeps the directory of the last one open,
// so that neighbours are reached without walking the whole path again. Every
// access stays confined to the root. A Cursor is for one goroutine.
type Cursor struct {
	r       *Repo
	dir     string
	sub     *os.Root
	buf     []byte
	content bytes.Buffer // of the file being hashed

	links map[string]bool // directory -> it or one above it is a link
}

// Cursor returns a new cursor; Close it.
func (r *Repo) Cursor() *Cursor { return &Cursor{r: r} }

// Close releases the open directory.
func (c *Cursor) Close() {
	if c.sub != nil {
		_ = c.sub.Close()
		c.sub = nil
	}
}

// at returns the root to ask and the name to ask it for. rel is slash
// separated and already known to be local.
func (c *Cursor) at(rel string) (*os.Root, string) {
	dir, base := path.Split(rel)
	if dir == "" {
		return c.r.root, base
	}
	if c.sub == nil || c.dir != dir {
		c.Close()
		sub, err := c.r.root.OpenRoot(filepath.FromSlash(path.Clean(dir)))
		if err != nil {
			return c.r.root, filepath.FromSlash(rel) // let the full path say why
		}
		c.dir, c.sub = dir, sub
	}
	return c.sub, base
}

// linked says whether dir is reached through a symbolic link. git may list a
// tracked file below a directory that has since become a link; such a path is
// not the file git means, and the link may lead to what must not be searched.
func (c *Cursor) linked(dir string) bool {
	if dir == "." || dir == "/" || dir == "" {
		return false
	}
	if is, known := c.links[dir]; known {
		return is
	}
	is := c.linked(path.Dir(dir))
	if !is {
		li, err := c.r.root.Lstat(filepath.FromSlash(dir))
		is = err == nil && li.Mode()&fs.ModeSymlink != 0
	}
	if c.links == nil {
		c.links = map[string]bool{}
	}
	c.links[dir] = is
	return is
}

// insideGit says whether a path leads into git's own directory.
func insideGit(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}

func (c *Cursor) openRegular(rel string) (*os.File, fs.FileInfo, error) {
	if !filepath.IsLocal(filepath.FromSlash(rel)) || insideGit(rel) || c.linked(path.Dir(rel)) {
		return nil, nil, ErrOutside
	}
	root, name := c.at(rel)
	li, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !li.Mode().IsRegular() {
		return nil, nil, errors.New(SkipSpecial)
	}
	// O_NONBLOCK: a FIFO swapped in after the Lstat must not hang the open.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errors.New(SkipSpecial)
	}
	return f, info, nil
}

// Read returns the content of a regular file inside the root, up to
// MaxFileBytes. Links and special files are refused. The bytes are valid until
// the next Read of this cursor.
func (c *Cursor) Read(rel string) ([]byte, error) {
	f, info, err := c.openRegular(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if info.Size() > MaxFileBytes {
		return nil, errors.New(SkipTooBig)
	}
	// One byte more than the size shows a file that grew meanwhile.
	want := int(info.Size()) + 1
	if cap(c.buf) < want {
		c.buf = make([]byte, want, max(want, 64<<10))
	}
	n, err := io.ReadFull(f, c.buf[:want])
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return c.buf[:n], nil
	case err != nil:
		return nil, err
	}
	rest, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1-int64(n)))
	if err != nil {
		return nil, err
	}
	return append(c.buf[:n:n], rest...), nil
}
