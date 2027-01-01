// SPDX-License-Identifier: AGPL-3.0-only

package repo

import (
	"bytes"
	"context"
	"crypto/sha1" // #nosec G505 -- git's object name, not a security boundary.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vAudience/askur-find/internal/names"
	"github.com/vAudience/askur-find/internal/visible"
)

// Limits against hostile or merely huge trees.
const (
	MaxFileBytes  = 1 << 20  // larger files are listed, not searched
	maxHashBytes  = 64 << 20 // larger files are not even hashed
	maxFiles      = 200_000
	maxDepth      = 64
	sniffBytes    = 8000
	shortCommit   = 10
	RacyWindow    = 2 * time.Second
	objectSHA256  = "sha256"
	modeSymlink   = "120000"
	modeSubmodule = "160000"
)

// Reasons why a file's content is not searched.
const (
	SkipSecret  = "may hold secrets"
	SkipTooBig  = "too large"
	SkipBinary  = "binary"
	SkipLink    = "symbolic link"
	SkipSpecial = "not a regular file"
	SkipUnread  = "could not be read"
)

// ErrOutside is returned for a path that would leave the root.
var ErrOutside = errors.New("path is outside the repository root")

// Repo is one opened root.
type Repo struct {
	Root  string // absolute; nothing outside it is read
	ID    string // shared by all work trees of one repository
	IsGit bool
	// Elsewhere says that the directory has a ".git" whose configuration puts
	// the work tree in another place: it is read as a plain directory.
	Elsewhere bool

	top    string // of the work tree
	root   *os.Root
	format string
}

// Stat is what makes a file "unchanged" without reading it again.
type Stat struct {
	Size, MtimeNs, CtimeNs int64
	Inode                  uint64
}

// File is one file of the scan.
type File struct {
	Path string // slash separated, relative to Root
	Hash string // git blob name of the content on disk
	Lang string
	Skip string // why the content is not searched; "" = searched
	Stat Stat
}

// Cached is a remembered Stat with the hash and skip reason found then.
type Cached struct {
	Stat   Stat
	Hash   string
	Skip   string
	SeenNs int64
}

// State is the tree at one moment.
type State struct {
	Commit  string   // short commit, "" without git or before the first commit
	Differs []string // files that are not as in Commit (changed, new, deleted)
	Files   []File   // sorted by path
	Cut     int      // files beyond the file limit, not looked at
	Nested  []Nested // repositories inside this one; not looked into
	Deep    int      // directories nested beyond the limit, not looked into
	Sparse  int      // tracked files a sparse checkout leaves out

	Excluded  int    // files and directories that ignore rules keep out
	Dropped   int    // ignore rules that were not applied
	FirstDrop string // where the first of them stands, and why
	Inner     int    // repositories inside a plain directory, read as part of it
}

// Nested is a repository or submodule inside the root. git lists it as one
// entry, and what it holds belongs to it.
type Nested struct {
	Path      string
	CheckedIn bool // it has files to search: a ".git" of its own
}

// Open opens dir. With wholeRepo a directory inside a git work tree is widened
// to the work tree's top; otherwise dir itself is the root.
func Open(ctx context.Context, dir string, wholeRepo bool) (*Repo, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if abs, err = filepath.EvalSymlinks(abs); err != nil {
		return nil, err
	}
	r := &Repo{Root: abs, ID: abs}
	if top := workTree(abs); top != "" {
		// git's idea of the work tree comes from configuration (core.worktree)
		// that may point anywhere. It is used only where it agrees with the
		// directory that holds ".git"; otherwise this is a plain directory.
		said, err := gitLine(ctx, abs, "rev-parse", "--show-toplevel")
		if err == nil {
			said, err = filepath.EvalSymlinks(said)
		}
		if err != nil {
			// Read as a plain directory it would show what only git knows to
			// be ignored.
			return nil, fmt.Errorf("%s is a git work tree, but git does not answer, and without it ignored files would be searched: %w",
				visible.Name(top), err)
		}
		if said == top {
			common, err := gitLine(ctx, abs, "rev-parse", "--git-common-dir")
			if err != nil {
				return nil, err
			}
			if !filepath.IsAbs(common) {
				common = filepath.Join(abs, common)
			}
			r.IsGit, r.ID, r.top = true, filepath.Clean(common), top
			if wholeRepo {
				r.Root = top // a sub-directory root has its own index rows
			}
			if r.format, err = gitLine(ctx, abs, "rev-parse", "--show-object-format"); err != nil {
				r.format = ""
			}
		} else {
			r.Elsewhere = true
		}
	}
	if r.root, err = os.OpenRoot(r.Root); err != nil {
		return nil, err
	}
	return r, nil
}

// workTree is the nearest directory at or above dir that holds ".git".
func workTree(dir string) string {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			return ""
		}
		dir = up
	}
}

// Close releases the root handle.
func (r *Repo) Close() error { return r.root.Close() }

// Read returns the content of a regular file inside the root, up to
// MaxFileBytes. Links and special files are refused.
func (r *Repo) Read(rel string) ([]byte, error) {
	c := r.Cursor()
	defer c.Close()
	return c.Read(rel)
}

func (r *Repo) newHash(size int64) hash.Hash {
	var h hash.Hash
	if r.format == objectSHA256 {
		h = sha256.New()
	} else {
		h = sha1.New() // #nosec G401 -- see import.
	}
	_, _ = io.WriteString(h, "blob "+strconv.FormatInt(size, 10)+"\x00")
	return h
}

// HashBytes is the git blob name of b.
func (r *Repo) HashBytes(b []byte) string {
	h := r.newHash(int64(len(b)))
	_, _ = h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// Scan lists the files under the root with their content hashes. cache holds
// what an earlier scan of this root saw; unchanged files are not read again.
func (r *Repo) Scan(ctx context.Context, cache map[string]Cached) (*State, error) {
	st := &State{}
	var paths []string
	var tree map[string]treeEntry
	var sparse map[string]bool // tracked, not meant to be here
	ignore := newIgnorer()
	err := ignore.takeAbove(r)
	if err != nil {
		return nil, err
	}
	c := r.Cursor()
	defer c.Close()
	if r.IsGit {
		if paths, tree, sparse, err = r.listGit(ctx, st); err == nil {
			err = ignore.takeListed(c, paths)
		}
	} else {
		paths, err = r.listWalk(ctx, c, ignore, st)
	}
	if err != nil {
		return nil, err
	}
	st.Dropped, st.FirstDrop = ignore.dropped, ignore.first
	sort.Strings(paths)
	if len(paths) > maxFiles {
		st.Cut, paths = len(paths)-maxFiles, paths[:maxFiles]
	}
	paths = slices.Compact(paths) // a conflicted path is listed once per stage
	looked, err := r.lookAll(ctx, paths, cache)
	if err != nil {
		return nil, err
	}
	present := make(map[string]bool, len(paths))
	for i, p := range paths {
		f := looked[i]
		if f.Path == "" {
			if r.IsGit {
				if n, ok := r.nested(p, tree); ok {
					skip, err := ignore.ignored(func() bool { return ignore.matchDir(n.Path) })
					if err != nil {
						return nil, err
					}
					if !skip {
						st.Nested = append(st.Nested, n)
					}
				}
			}
			continue
		}
		present[p] = true
		if r.IsGit {
			if e, tracked := tree[p]; !tracked || (f.Hash != "" && e.hash != f.Hash) {
				st.Differs = append(st.Differs, p)
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		skip, err := ignore.ignored(func() bool { return ignore.matchPath(p) })
		if err != nil {
			return nil, err
		}
		if skip {
			st.Excluded++
			continue
		}
		st.Files = append(st.Files, f)
	}
	for p, e := range tree {
		if e.mode == modeSubmodule || present[p] || r.exists(p) {
			continue
		}
		if sparse[p] {
			st.Sparse++
		} else {
			st.Differs = append(st.Differs, p)
		}
	}
	sort.Strings(st.Differs)
	return st, nil
}

// lookAll looks at every path, several at a time; a path that is not a file
// here leaves its place empty.
func (r *Repo) lookAll(ctx context.Context, paths []string, cache map[string]Cached) ([]File, error) {
	out := make([]File, len(paths))
	// Runs of neighbours, so that each worker opens a directory once.
	const run = 64
	var next atomic.Int64
	var wg sync.WaitGroup
	for range Workers() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := r.Cursor()
			defer c.Close()
			for ctx.Err() == nil {
				from := int(next.Add(run)) - run
				if from >= len(paths) {
					return
				}
				for i := from; i < min(from+run, len(paths)); i++ {
					if f, ok := c.look(paths[i], cache[paths[i]]); ok {
						out[i] = f
					}
				}
			}
		}()
	}
	wg.Wait()
	return out, ctx.Err()
}

// nested says whether a listed path that is no file is a repository of its own:
// git ends an untracked one with "/", and knows a submodule by its mode.
func (r *Repo) nested(p string, tree map[string]treeEntry) (Nested, bool) {
	dir, untracked := strings.CutSuffix(p, "/")
	li, err := r.root.Lstat(filepath.FromSlash(dir))
	if err != nil || !li.IsDir() {
		return Nested{}, false
	}
	_, err = r.root.Lstat(filepath.FromSlash(dir + "/.git"))
	if err != nil && !untracked && tree[dir].mode != modeSubmodule {
		return Nested{}, false
	}
	return Nested{Path: dir, CheckedIn: err == nil}, true
}

func (r *Repo) exists(rel string) bool {
	_, err := r.root.Lstat(filepath.FromSlash(rel))
	return err == nil
}

// look stats one path and hashes it unless the cache already answers.
func (cur *Cursor) look(p string, c Cached) (File, bool) {
	r := cur.r
	name := filepath.FromSlash(p)
	if !filepath.IsLocal(name) || insideGit(p) || cur.linked(path.Dir(p)) {
		return File{}, false
	}
	root, base := cur.at(p)
	li, err := root.Lstat(base)
	if err != nil || li.IsDir() {
		return File{}, false // deleted, a submodule, or outside the root
	}
	f := File{Path: p, Lang: Lang(p), Stat: statOf(li)}
	if li.Mode()&fs.ModeSymlink != 0 {
		f.Skip = SkipLink
		if target, err := root.Readlink(base); err == nil {
			f.Hash = r.HashBytes([]byte(target))
		}
		return f, true
	}
	if !li.Mode().IsRegular() {
		f.Skip = SkipSpecial
		return f, true
	}
	// A write in the same clock tick as the last look could leave the stat
	// unchanged; such "racy" entries are read again.
	if c.Hash != "" && c.Stat == f.Stat && c.SeenNs-f.Stat.MtimeNs > int64(RacyWindow) {
		f.Hash, f.Skip = c.Hash, c.Skip
		if SecretName(p) {
			f.Skip = SkipSecret
		}
		return f, true
	}
	f.Hash, f.Skip = cur.hashFile(p, li.Size())
	return f, true
}

func (cur *Cursor) hashFile(p string, size int64) (hashed, skip string) {
	r := cur.r
	if SecretName(p) {
		skip = SkipSecret
	} else if size > MaxFileBytes {
		skip = SkipTooBig
	}
	if size > maxHashBytes {
		return "", skip
	}
	f, info, err := cur.openRegular(p)
	if err != nil {
		return "", SkipUnread
	}
	defer func() { _ = f.Close() }()
	h := r.newHash(info.Size())
	content := &cur.content // one buffer for all the files of a worker
	content.Reset()
	var sink io.Writer = h
	if skip == "" {
		content.Grow(int(min(info.Size(), MaxFileBytes)) + bytes.MinRead)
		sink = io.MultiWriter(h, content)
	}
	if _, err := io.Copy(sink, io.LimitReader(f, maxHashBytes)); err != nil {
		return "", SkipUnread
	}
	if b := content.Bytes(); skip == "" {
		switch {
		case bytes.IndexByte(b[:min(len(b), sniffBytes)], 0) >= 0:
			skip = SkipBinary
		case HoldsKey(b):
			skip = SkipSecret
		}
	}
	return hex.EncodeToString(h.Sum(nil)), skip
}

func statOf(li fs.FileInfo) Stat {
	s := Stat{Size: li.Size(), MtimeNs: li.ModTime().UnixNano()}
	if sys, ok := li.Sys().(*syscall.Stat_t); ok {
		s.Inode = sys.Ino
		s.CtimeNs = ctimeNs(sys)
	}
	return s
}

type treeEntry struct{ mode, hash string }

// listGit returns tracked and untracked-but-not-ignored paths, the tree of HEAD
// to compare with, and the paths a sparse checkout is told to leave out.
func (r *Repo) listGit(ctx context.Context, st *State) ([]string, map[string]treeEntry, map[string]bool, error) {
	// -t puts a letter before each path: S for one to leave out.
	out, err := git(ctx, r.Root, "ls-files", "-z", "-t", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, nil, nil, err
	}
	paths, sparse := nulFields(out), map[string]bool{}
	for i, rec := range paths {
		letter, p, _ := strings.Cut(rec, " ")
		if letter == "S" {
			sparse[p] = true
		}
		paths[i] = p
	}
	tree := map[string]treeEntry{}
	head, err := gitLine(ctx, r.Root, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return paths, tree, sparse, nil // no commit yet: every file "differs"
	}
	st.Commit = head[:min(shortCommit, len(head))]
	if out, err = git(ctx, r.Root, "ls-tree", "-r", "-z", head); err != nil {
		return nil, nil, nil, err
	}
	for _, rec := range nulFields(out) {
		meta, p, ok := strings.Cut(rec, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 {
			tree[p] = treeEntry{mode: f[0], hash: f[2]}
		}
	}
	return paths, tree, sparse, nil
}

// listWalk lists a directory without git, honouring its ignore files. Links
// are listed, never followed.
func (r *Repo) listWalk(ctx context.Context, c *Cursor, ignore *ignorer, st *State) ([]string, error) {
	var paths []string
	err := fs.WalkDir(r.root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable directory is left out
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p != "." && d.IsDir() && (d.Name() == ".git" || d.Name() == ".hg" || d.Name() == ".svn") {
			return fs.SkipDir
		}
		skip, err := ignore.ignored(func() bool { return p != "." && ignore.matchOne(p, d.IsDir()) })
		if err != nil {
			return err
		}
		if skip {
			st.Excluded++
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if strings.Count(p, "/") >= maxDepth {
				st.Deep++
				return fs.SkipDir
			}
			files := []string{gitIgnore, otherIgnore, names.IgnoreFile}
			if li, err := r.root.Lstat(filepath.FromSlash(path.Join(p, ".git"))); err == nil {
				if p != "." {
					st.Inner++
				}
				if li.IsDir() {
					files = append([]string{gitExclude}, files...)
				}
			}
			return ignore.takeIn(c, p, files...)
		}
		if len(paths) <= maxFiles {
			paths = append(paths, p)
		}
		return nil
	})
	return paths, err
}

// ChangedSince lists the paths changed between a commit-ish or date and HEAD;
// files that differ from HEAD are added by the caller.
func (r *Repo) ChangedSince(ctx context.Context, since string) (map[string]bool, error) {
	if !r.IsGit {
		t, err := time.Parse(time.DateOnly, since)
		if err != nil {
			return nil, errors.New("without git, --since takes a date (YYYY-MM-DD)")
		}
		st, err := r.Scan(ctx, nil)
		if err != nil {
			return nil, err
		}
		out := map[string]bool{}
		for _, f := range st.Files {
			if f.Stat.MtimeNs >= t.UnixNano() {
				out[f.Path] = true
			}
		}
		return out, nil
	}
	if since == "" || strings.HasPrefix(since, "-") {
		return nil, errors.New("--since takes a commit, branch, tag or date")
	}
	var out []byte
	var err error
	if rev, verr := gitLine(ctx, r.Root, "rev-parse", "--verify", "--quiet", since+"^{commit}"); verr == nil {
		out, err = git(ctx, r.Root, "diff-tree", "-r", "-z", "--name-only", "--no-renames", "--relative", rev, "HEAD")
	} else {
		if _, terr := time.Parse(time.DateOnly, since); terr != nil {
			return nil, errors.New("--since takes a commit, branch, tag or date (YYYY-MM-DD)")
		}
		out, err = git(ctx, r.Root, "log", "-z", "--no-show-signature", "--no-renames", "--relative", "--since="+since+" 00:00:00", "--name-only", "--format=")
	}
	if err != nil {
		return nil, err
	}
	changed := map[string]bool{}
	for _, p := range nulFields(out) {
		changed[strings.TrimLeft(p, "\n")] = true
	}
	return changed, nil
}
