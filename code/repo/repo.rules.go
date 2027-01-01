// SPDX-License-Identifier: AGPL-3.0-only

package repo

// Where ignore rules come from. A file with rules was put there to keep other
// files out. So one that exists and cannot be read ends the call, whichever
// tool it belongs to; docs/design.md says what happens to a single line.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/vAudience/askur-find/internal/names"
	"github.com/vAudience/askur-find/internal/visible"
)

const (
	gitIgnore   = ".gitignore"
	otherIgnore = ".ignore"
	gitExclude  = ".git/info/exclude"
)

// fixRules ends every error about a rule file.
const fixRules = "; nothing is searched, because it may keep files out"

// readRules returns the content of a rule file; nil when there is none. A
// directory of that name holds no rules.
func readRules(root *os.Root, name, shown string) ([]byte, error) {
	fail := func(why string) ([]byte, error) {
		return nil, errors.New("the ignore file " + visible.Name(shown) + " " + why + fixRules)
	}
	li, err := root.Lstat(filepath.FromSlash(name))
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR),
		// In a directory that cannot be entered no other file can be read either.
		errors.Is(err, fs.ErrPermission):
		return nil, nil
	case err != nil:
		return fail("cannot be looked at (" + reason(err) + ")")
	case li.IsDir():
		return nil, nil
	case li.Mode()&fs.ModeSymlink != 0:
		return fail("is a link, and links are not followed")
	case !li.Mode().IsRegular():
		return fail("is not a regular file")
	case li.Size() > MaxFileBytes:
		return fail("is larger than 1 MiB")
	}
	f, err := root.OpenFile(filepath.FromSlash(name), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fail("cannot be read (" + reason(err) + ")")
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	switch {
	case err != nil:
		return fail("cannot be read (" + reason(err) + ")")
	case len(b) > MaxFileBytes:
		return fail("is larger than 1 MiB")
	}
	return b, nil
}

// reason is an error without the path, which the message names already.
func reason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	return err.Error()
}

// take adds the rules of one file. base is its directory from the top of the
// file system. The tool's own file is written for it: a line in it that cannot
// be applied is a mistake to put right, and the call ends. The files of other
// tools hold what those understand: such lines are counted, and the answer says
// how many there are.
func (g *ignorer) take(root *os.Root, name, base, shown string) error {
	content, err := readRules(root, name, shown)
	if err != nil {
		return err
	}
	bad := g.add(base, content)
	if len(bad) == 0 {
		return nil
	}
	first := fmt.Sprintf("%s line %d: %s", visible.Name(shown), bad[0].line, bad[0].why)
	if path.Base(name) == names.IgnoreFile {
		return errors.New("a rule in an ignore file cannot be applied: " + first + fixRules)
	}
	if g.dropped == 0 {
		g.first = first
	}
	g.dropped += len(bad)
	return nil
}

// fromTop is an absolute directory as a slash path without the leading slash.
func fromTop(dir string) string { return strings.Trim(filepath.ToSlash(dir), "/") }

// takeAbove adds the rules that stand above the root: the tool's own file from
// every directory, the files of other tools from the top of the work tree.
func (g *ignorer) takeAbove(r *Repo) error {
	g.prefix = fromTop(r.Root) + "/"
	if g.prefix == "/" {
		g.prefix = ""
		return nil
	}
	var dirs []string
	for dir := r.Root; filepath.Dir(dir) != dir; {
		dir = filepath.Dir(dir)
		dirs = append(dirs, dir)
	}
	slices.Reverse(dirs)
	for _, dir := range dirs {
		files := []string{names.IgnoreFile}
		if r.IsGit && within(r.top, dir) {
			files = []string{otherIgnore, names.IgnoreFile}
		}
		for _, name := range files {
			if err := g.takeAt(dir, name); err != nil {
				return err
			}
		}
	}
	// A rule for a directory above the root, or for the root itself, holds for
	// everything in it.
	parts := strings.Split(strings.TrimSuffix(g.prefix, "/"), "/")
	for i := range parts {
		g.all = g.all || g.match(strings.Join(parts[:i+1], "/"), true)
	}
	return nil
}

// takeAt reads a rule file of a directory outside the root. Most have none:
// that is asked first, since a directory one may pass through need not be one
// that can be opened.
func (g *ignorer) takeAt(dir, name string) error {
	shown := filepath.Join(dir, name)
	if _, err := os.Lstat(shown); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.New("the ignore file " + visible.Name(shown) + " cannot be read (" + reason(err) + ")" + fixRules)
	}
	defer func() { _ = root.Close() }()
	return g.take(root, name, fromTop(dir), shown)
}

func within(top, dir string) bool {
	rel, err := filepath.Rel(top, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// takeListed adds the rules of every directory that holds a listed path. git
// need not list the rule files themselves: one may be ignored in its turn.
func (g *ignorer) takeListed(c *Cursor, paths []string) error {
	seen := map[string]bool{".": true}
	dirs := []string{"."}
	for _, p := range paths {
		for dir := path.Dir(strings.TrimSuffix(p, "/")); !seen[dir] && dir != "/"; dir = path.Dir(dir) {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs[1:]) // a directory comes after those above it
	for _, dir := range dirs {
		if insideGit(dir) || !filepath.IsLocal(filepath.FromSlash(dir)) || c.linked(dir) {
			continue // no file is taken from there either
		}
		// What git makes of its own file it says itself.
		if err := g.takeIn(c, dir, otherIgnore, names.IgnoreFile); err != nil {
			return err
		}
	}
	return nil
}

// takeIn adds the rules of files in one directory of the root.
func (g *ignorer) takeIn(c *Cursor, dir string, files ...string) error {
	for _, name := range files {
		rel := path.Join(dir, name)
		root, base := c.at(rel)
		if name == gitExclude {
			root, base = c.r.root, rel
		}
		above := strings.TrimSuffix(g.prefix+ignoreBase(dir), "/")
		if err := g.take(root, base, above, rel); err != nil {
			return err
		}
	}
	return nil
}

// ignoreBase is the directory an ignore file's patterns start from.
func ignoreBase(dir string) string {
	if dir == "." {
		return ""
	}
	return dir
}
