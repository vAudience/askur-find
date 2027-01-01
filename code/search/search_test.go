// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/code/index"
)

const lib = `package lib

// parseHTTPHeader reads one header.
func parseHTTPHeader(line string) string { return line }

func caller() {
	_ = parseHTTPHeader("a")
}
`

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func fixture(t *testing.T) string {
	t.Helper()
	t.Setenv(index.EnvCacheDir, t.TempDir())
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	write(t, dir, "lib/lib.go", lib)
	write(t, dir, "web/a.ts", "import { parseHTTPHeader } from './x';\nconst y = parseHTTPHeader('b');\n")
	write(t, dir, "docs/a.md", "# Headers\n\nThe header parser refuses folded lines.\n")
	write(t, dir, ".env", "PARSE_SECRET=parseHTTPHeader\n")
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-qm", "x")
	return dir
}

func open(t *testing.T, dir string) *Engine {
	t.Helper()
	e, err := Open(context.Background(), dir, true)
	require.NoError(t, err)
	t.Cleanup(e.Close)
	return e
}

func find(t *testing.T, e *Engine, req FindRequest) *Answer {
	t.Helper()
	a, err := e.Find(context.Background(), req)
	require.NoError(t, err)
	return a
}

func TestFindDefinitionThenMentions(t *testing.T) {
	dir := fixture(t)
	a := find(t, open(t, dir), FindRequest{Query: "parseHTTPHeader"})

	require.GreaterOrEqual(t, len(a.Entries), 3)
	assert.Equal(t, Exact, a.Entries[0].Certainty)
	assert.Equal(t, "lib/lib.go", a.Entries[0].Path)
	text := a.Render()
	assert.Contains(t, text, "lib/lib.go:7  in caller:")
	assert.Contains(t, text, "web/a.ts:2")
	assert.NotContains(t, text, "web/a.ts:1", "the import adds nothing")
	assert.NotContains(t, text, "PARSE_SECRET")
	assert.Contains(t, text, "files as committed")
}

func TestFindByWordsAndFilters(t *testing.T) {
	e := open(t, fixture(t))

	a := find(t, e, FindRequest{Query: "http header"})
	require.NotEmpty(t, a.Entries)
	assert.Equal(t, Likely, a.Entries[0].Certainty)

	a = find(t, e, FindRequest{Query: "parser folded refuses"})
	assert.Contains(t, a.Render(), "docs/a.md:1-3")
	assert.Contains(t, a.Render(), "3\tThe header parser refuses folded lines.")

	a = find(t, e, FindRequest{Query: "parseHTTPHeader", Langs: []string{"ts"}})
	for _, en := range a.Entries {
		assert.Equal(t, "web/a.ts", en.Path)
	}

	a = find(t, e, FindRequest{Query: "parseHTTPHeader", Paths: []string{"lib/"}, Kinds: []string{"func"}})
	require.Len(t, a.Entries, 1)

	a = find(t, e, FindRequest{Query: "no_such_thing_at_all"})
	assert.Contains(t, a.Render(), "no match")

	a = find(t, e, FindRequest{Query: "parseHTTPHeader", Since: "HEAD"})
	assert.Empty(t, a.Entries)
}

func TestBudgetAndMore(t *testing.T) {
	e := open(t, fixture(t))
	first := find(t, e, FindRequest{Query: "parseHTTPHeader", Budget: 1})
	require.Len(t, first.Entries, 1)
	require.NotZero(t, first.Omitted)
	assert.Contains(t, first.Render(), "--more "+first.More)

	rest, err := e.More(context.Background(), first.More, 10_000)
	require.NoError(t, err)
	assert.Len(t, rest.Entries, first.Omitted)
	for _, en := range rest.Entries {
		assert.NotEmpty(t, en.Handle)
		opened, err := e.Open(context.Background(), 0, en.Handle)
		require.NoError(t, err)
		assert.NotEmpty(t, opened.Entries)
	}
}

// A handle shows its place, follows it when only the rest of the file changed,
// and refuses once the place itself changed.
func TestHandleNeverShowsSomethingElse(t *testing.T) {
	dir := fixture(t)
	a := find(t, open(t, dir), FindRequest{Query: "parseHTTPHeader"})
	handle := a.Entries[0].Handle
	openText := func() string {
		got, err := open(t, dir).Open(context.Background(), 0, handle)
		require.NoError(t, err)
		return got.Render()
	}
	assert.Contains(t, openText(), "4\tfunc parseHTTPHeader(line string) string { return line }")

	write(t, dir, "lib/lib.go", strings.Replace(lib, "package lib\n", "package lib\n\nconst moved = 1\n", 1))
	got := openText()
	assert.Contains(t, got, "unchanged, now at")
	assert.Contains(t, got, "6\tfunc parseHTTPHeader")
	assert.Contains(t, got, "1 files differ")

	write(t, dir, "lib/lib.go", strings.Replace(lib, "return line }", "return line + \"!\" }", 1))
	got = openText()
	assert.Contains(t, got, "has changed since; not shown")
	assert.NotContains(t, got, "\"!\"")
	assert.Contains(t, got, "next: askur-find open lib/lib.go:3-4")

	require.NoError(t, os.Remove(filepath.Join(dir, "lib/lib.go")))
	assert.Contains(t, openText(), "gone")
}

func TestOpenAndMap(t *testing.T) {
	e := open(t, fixture(t))
	ctx := context.Background()
	text := func(a *Answer, err error) string {
		require.NoError(t, err)
		return a.Render()
	}
	assert.Contains(t, text(e.Open(ctx, 0, "lib/lib.go#caller")), "7\t\t_ = parseHTTPHeader")
	assert.Contains(t, text(e.Open(ctx, 0, "lib.go:3-4")), "3\t// parseHTTPHeader reads")
	assert.Contains(t, text(e.Open(ctx, 0, ".env")), "not shown")
	assert.NotContains(t, text(e.Open(ctx, 0, ".env")), "PARSE_SECRET")
	assert.Contains(t, text(e.Open(ctx, 0, "../../etc/passwd")), "no file or handle")
	assert.Contains(t, text(e.Map(ctx, "lib/lib.go", 0)), "func caller()")
	got := text(e.Map(ctx, ".", 0))
	assert.Contains(t, got, "lib/  1 files")
	assert.Contains(t, got, ".env  (may hold secrets)")
	assert.Contains(t, text(e.Map(ctx, "web/a.ts", 0)), "const y")
}

func TestOneCommandAnswers(t *testing.T) {
	dir := fixture(t)
	write(t, dir, "lib/gate.go", "// Package lib decides here whether a visitor who\n// asks too often is turned away.\n\npackage lib\n\nfunc check() bool {\n\treturn true\n}\n")
	e := open(t, dir)

	got := find(t, e, FindRequest{Query: "where is a visitor turned away for asking too often"}).Render()
	assert.Contains(t, got, "lib/gate.go:1-2", "a comment no definition holds")
	assert.Contains(t, got, "asks too often is turned away")

	got = find(t, e, FindRequest{Query: "parseHTTPHeader", More: []string{"check", "nothing_like_it"}}).Render()
	assert.Contains(t, got, "== parseHTTPHeader")
	assert.Contains(t, got, "== check")
	assert.Contains(t, got, "== nothing_like_it")
	assert.Contains(t, got, "6\tfunc check() bool {", "the body comes with the hit")

	a, err := e.Open(context.Background(), 0, "lib/lib.go:1-2,6-7", "lib/gate.go#check")
	require.NoError(t, err)
	out := a.Render()
	for _, want := range []string{"lib/lib.go:1-2", "lib/lib.go:6-7", "lib/gate.go:6-8", "next: askur-find find check"} {
		assert.Contains(t, out, want)
	}
}

func TestLongBodyIsCutAndSaysSo(t *testing.T) {
	dir := fixture(t)
	write(t, dir, "lib/long.go", "package lib\n\nfunc long() {\n"+strings.Repeat("\t_ = 1\n", 100)+"\t_ = \"the needle\"\n}\n")
	a := find(t, open(t, dir), FindRequest{Query: "long"})

	require.NotEmpty(t, a.Entries)
	assert.True(t, a.Entries[0].Clipped)
	assert.Contains(t, a.Render(), "next: askur-find open "+a.Entries[0].Handle)
}

func TestNoteSections(t *testing.T) {
	dir := fixture(t)
	write(t, dir, "docs/b.md", "intro\n\n# Guide\n\n## Releases\n\n```\n# not a heading\n```\nOnly at night.\n\n## Other\n\ntext\n")
	e := open(t, dir)
	ctx := context.Background()

	m, err := e.Map(ctx, "docs/b.md", 0)
	require.NoError(t, err)
	assert.Contains(t, m.Render(), "§ Guide › Releases")
	assert.NotContains(t, m.Render(), "not a heading")

	o, err := e.Open(ctx, 0, "docs/b.md#Releases")
	require.NoError(t, err)
	assert.Contains(t, o.Render(), "Only at night.")
	assert.NotContains(t, o.Render(), "## Other")

	assert.Contains(t, find(t, e, FindRequest{Query: "night", Langs: []string{"md"}}).Render(), "in Releases: Only at night.")
}

func TestTextFromFilesCannotSteerTheTerminal(t *testing.T) {
	dir := fixture(t)
	write(t, dir, "x.txt", "needle \x1b]0;owned\x07 \u202e end\n")
	got := find(t, open(t, dir), FindRequest{Query: "needle"}).Render()
	assert.Contains(t, got, "needle")
	assert.NotContains(t, got, "\x1b")
	assert.NotContains(t, got, "\u202e")
}

func TestWorkTreesShareOneIndexAndReadersRunTogether(t *testing.T) {
	dir := fixture(t)
	other := filepath.Join(t.TempDir(), "wt")
	gitRun(t, dir, "worktree", "add", "-q", other)
	write(t, other, "lib/only.go", "package lib\n\nfunc onlyThere() {}\n")

	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			root := dir
			if i%2 == 1 {
				root = other
			}
			e, err := Open(context.Background(), root, true)
			if !assert.NoError(t, err) {
				return
			}
			defer e.Close()
			a, err := e.Find(context.Background(), FindRequest{Query: "onlyThere"})
			if assert.NoError(t, err) {
				assert.Equal(t, root == other, len(a.Entries) > 0, a.Render())
			}
		}()
	}
	wg.Wait()

	cache := os.Getenv(index.EnvCacheDir)
	dirs, err := os.ReadDir(cache)
	require.NoError(t, err)
	require.Len(t, dirs, 1, "one index for both work trees")
	info, err := dirs[0].Info()
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	db, err := os.Stat(filepath.Join(cache, dirs[0].Name(), "code-v4.db"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), db.Mode().Perm())
}

func TestIndexMayNotLiveInTheSearchedTree(t *testing.T) {
	dir := fixture(t)
	t.Setenv(index.EnvCacheDir, filepath.Join(dir, "cache"))
	_, err := Open(context.Background(), dir, true)
	assert.Error(t, err)
}
