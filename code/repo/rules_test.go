// SPDX-License-Identifier: AGPL-3.0-only

package repo

// What a rule names stays out; where that cannot be held, the call ends or the
// answer says so.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/internal/names"
)

// scanned scans dir as the root and returns the paths.
func scanned(t *testing.T, dir string) (*State, []string, error) {
	t.Helper()
	r, err := Open(context.Background(), dir, false)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = r.Close() }()
	st, err := r.Scan(context.Background(), nil)
	if err != nil {
		return nil, nil, err
	}
	var paths []string
	for _, f := range st.Files {
		paths = append(paths, f.Path)
	}
	return st, paths, nil
}

func paths(t *testing.T, dir string) []string {
	t.Helper()
	_, got, err := scanned(t, dir)
	require.NoError(t, err)
	return got
}

// tree is a directory with a file to keep out and one to show, at the top and
// in "sub".
func tree(t *testing.T, withGit bool) string {
	t.Helper()
	dir := t.TempDir()
	if withGit {
		gitRun(t, dir, "init", "-q")
	}
	for _, p := range []string{"private.md", "open.md", "sub/private.md", "sub/open.md"} {
		write(t, dir, p, "x\n")
	}
	return dir
}

func eachKind(t *testing.T, f func(t *testing.T, withGit bool)) {
	t.Run("git", func(t *testing.T) { f(t, true) })
	t.Run("plain", func(t *testing.T) { f(t, false) })
}

// git need not list a rule file for it to count.
func TestIgnoredRuleFileCounts(t *testing.T) {
	for name, hide := range map[string]string{".gitignore": ".gitignore", "exclude": ".git/info/exclude"} {
		for _, rules := range []string{names.IgnoreFile, ".ignore"} {
			t.Run(name+" "+rules, func(t *testing.T) {
				dir := tree(t, true)
				write(t, dir, rules, "private.md\n")
				write(t, dir, "sub/"+rules, "open.md\n")
				write(t, dir, hide, rules+"\n")
				got := paths(t, dir)
				assert.NotContains(t, got, "private.md")
				assert.NotContains(t, got, "sub/private.md")
				assert.NotContains(t, got, "sub/open.md")
				assert.Contains(t, got, "open.md")
			})
		}
	}
}

// A sub-directory as the root does not escape the rules above it.
func TestRulesAboveTheRootCount(t *testing.T) {
	eachKind(t, func(t *testing.T, withGit bool) {
		dir := tree(t, withGit)
		write(t, dir, names.IgnoreFile, "private.md\n")
		assert.Equal(t, []string{"open.md"}, paths(t, filepath.Join(dir, "sub")))

		write(t, dir, names.IgnoreFile, "/sub/private.md\n")
		assert.Equal(t, []string{"open.md"}, paths(t, filepath.Join(dir, "sub")))

		// The root itself is excluded.
		write(t, dir, "sub/deep/er/a.md", "x\n")
		write(t, dir, names.IgnoreFile, "sub/\n")
		st, got, err := scanned(t, filepath.Join(dir, "sub", "deep", "er"))
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Positive(t, st.Excluded)

		// A rule further down lets a file in again, as in git.
		write(t, dir, names.IgnoreFile, "*.md\n")
		write(t, dir, "sub/"+names.IgnoreFile, "!open.md\n")
		assert.Contains(t, paths(t, filepath.Join(dir, "sub")), "open.md")
		assert.NotContains(t, paths(t, filepath.Join(dir, "sub")), "private.md")
	})
}

// A rule file above the work tree counts too.
func TestRulesAboveTheWorkTreeCount(t *testing.T) {
	outer := t.TempDir()
	dir := filepath.Join(outer, "repo")
	write(t, dir, "private.md", "x\n")
	write(t, dir, "open.md", "x\n")
	gitRun(t, dir, "init", "-q")
	write(t, outer, names.IgnoreFile, "private.md\n")
	assert.Equal(t, []string{"open.md"}, paths(t, dir))
}

func TestRuleFileThatCannotBeReadEndsTheCall(t *testing.T) {
	for what, plant := range map[string]func(t *testing.T, file string){
		"is a link": func(t *testing.T, file string) {
			require.NoError(t, os.WriteFile(file+".real", []byte("private.md\n"), 0o600))
			require.NoError(t, os.Symlink(filepath.Base(file)+".real", file))
		},
		"larger than 1 MiB": func(t *testing.T, file string) {
			require.NoError(t, os.WriteFile(file, append([]byte("private.md\n"), bytes.Repeat([]byte("#"), MaxFileBytes)...), 0o600))
		},
		"cannot be read": func(t *testing.T, file string) {
			if os.Getuid() == 0 {
				t.Skip("root reads everything")
			}
			require.NoError(t, os.WriteFile(file, []byte("private.md\n"), 0o000))
		},
		"not a regular file": func(t *testing.T, file string) {
			require.NoError(t, syscall.Mkfifo(file, 0o600))
		},
	} {
		for _, name := range []string{names.IgnoreFile, ".ignore", ".gitignore", "sub/" + names.IgnoreFile} {
			t.Run(what+" "+name, func(t *testing.T) {
				eachKind(t, func(t *testing.T, withGit bool) {
					if withGit && name == ".gitignore" && what != "is a link" && what != "cannot be read" {
						t.Skip("read by git")
					}
					dir := tree(t, withGit)
					plant(t, filepath.Join(dir, name))
					_, _, err := scanned(t, dir)
					require.Error(t, err)
					assert.Contains(t, err.Error(), filepath.Base(name))
					if !withGit || name != ".gitignore" {
						assert.Contains(t, err.Error(), what)
					}
				})
			})
		}
	}
	// A directory of that name holds no rules.
	dir := tree(t, false)
	write(t, dir, ".ignore/a.md", "x\n")
	assert.Contains(t, paths(t, dir), ".ignore/a.md")
}

// A line that cannot be applied ends the call in the tool's own file, and is
// counted in the files of other tools.
func TestRuleThatCannotBeApplied(t *testing.T) {
	for _, rule := range []string{"[ab", `private.md\`, "[[:nope:]]x", "[z-a]", "[/]", "/", "!", strings.Repeat("a", maxIgnoreLine+1), strings.Repeat("*a", maxIgnoreStars+1)} {
		t.Run(rule[:min(len(rule), 12)], func(t *testing.T) {
			eachKind(t, func(t *testing.T, withGit bool) {
				dir := tree(t, withGit)
				write(t, dir, names.IgnoreFile, "# fine\n"+rule+"\n")
				_, _, err := scanned(t, dir)
				require.Error(t, err)
				assert.Contains(t, err.Error(), names.IgnoreFile+" line 2")

				require.NoError(t, os.Remove(filepath.Join(dir, names.IgnoreFile)))
				write(t, dir, ".ignore", "private.md\n"+rule+"\n")
				st, got, err := scanned(t, dir)
				require.NoError(t, err)
				assert.NotContains(t, got, "private.md", "the other rules hold")
				assert.Equal(t, 1, st.Dropped)
				assert.Contains(t, st.FirstDrop, ".ignore line 2")
			})
		})
	}
	dir := tree(t, false)
	write(t, dir, names.IgnoreFile, strings.Repeat("a\n", maxIgnoreRules)+"private.md\n")
	_, _, err := scanned(t, dir)
	assert.ErrorContains(t, err, "more than 2000 rules")
}

// The same patterns mean the same as in git.
func TestPatternsMeanWhatTheyMeanInGit(t *testing.T) {
	files := []string{
		"a", "b", "ab", "a b", "a ", "abc", "a.md", "b.md", "private.md", "Private.md", "#x", "!x", "x#", "a*b", "a?b", `a\b`,
		"[a]", "a]", "a-b", "a^b", "ä.md", "é", "1", "9x", "_", "sub/a", "sub/b.md", "sub/private.md", "sub/deep/a", "sub/deep/private.md",
		"dir/a", "dir/sub/a", "x/dir/a", "a+b", "a.b", "axb", "pri\nvate/x.md", "pri\nvate/y/x.md", "tab\t", "{a}", "a$", "(a)",
	}
	patterns := []string{
		"a", "/a", "a/", "*.md", "/*.md", "sub", "sub/", "/sub/", "sub/*", "sub/**", "**/a", "sub/**/a", "**/deep/**", "**", "a**b", "sub**", "su*/a",
		"***", "**/private.md", "[ab]", "[!ab]", "[^ab]", "[a-c]", "[]a]", "[!]a]", "[a-]", "a[-x]b", "a[!x]b", "[[:alpha:]]", "[[:alpha:]]rivate.md",
		"[[:digit:]]*", "[![:alpha:]]", "[[:upper:]]*", "[[:punct:]]x", "[[:space:]]", "a[[:space:]]b", "[[:lower:][:digit:]]", "[[:xdigit:]]", "[a[:digit:]]", `[\]a]`, `[\a]`, `[a\-c]`, `a[\\]b`,
		`priv\ate.md`, `\#x`, `\!x`, "#x", `a\*b`, `a\?b`, `a\\b`, `\[a\]`, `a\ `, "a ", "a  ", "?", "a?b", "ä.md", "[ä].md", "?.md", "é", "a.b", "a+b", "{a}", "a$", "(a)", "a^b",
		"pri*/", "pri*", "dir/a", "/dir/", "dir/**/a", "\ufeffa.md", "a\r", "sub?a", "sub[!x]a", "sub[+-9]a", "deep/a",
	}
	lists := make([]string, 0, len(patterns)+4)
	for _, p := range patterns {
		lists = append(lists, p+"\n")
	}
	lists = append(lists, "*.md\n!private.md\n", "sub/\n!sub/private.md\n", "*\n!*.md\n", "/*\n!/sub\n/sub/*\n!/sub/deep\n")

	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	gitRun(t, dir, "config", "core.ignorecase", "false")
	for _, text := range lists {
		write(t, dir, ".gitignore", text)
		cmd := exec.Command("git", "check-ignore", "--no-index", "-z", "--stdin")
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(strings.Join(files, "\x00") + "\x00")
		out, err := cmd.Output()
		if err != nil {
			require.Equal(t, 1, cmd.ProcessState.ExitCode(), "%q: %v", text, err)
		}
		want := map[string]bool{}
		for _, p := range nulFields(out) {
			want[p] = true
		}
		g := newIgnorer()
		require.Empty(t, g.add("", []byte(text)), "%q", text)
		for _, p := range files {
			if strings.ContainsAny(text, "?[") && strings.ContainsAny(p, "äé") {
				continue // one character here, two bytes in git
			}
			assert.Equal(t, want[p], g.matchPath(p), "rule %q, path %q", text, p)
		}
	}
}

func TestPatternsCountCharacters(t *testing.T) {
	for _, pattern := range []string{"?.md", "[ä].md", "[!b].md", "ä.md\t"} {
		g := newIgnorer()
		require.Empty(t, g.add("", []byte(pattern)))
		assert.True(t, g.matchPath("ä.md"), pattern)
	}
}

// What only git knows to be ignored is not searched because git is missing.
func TestWorkTreeWithoutGitIsNotSearched(t *testing.T) {
	dir := tree(t, true)
	write(t, dir, ".git/info/exclude", "private.md\n")
	assert.NotContains(t, paths(t, dir), "private.md")
	t.Setenv("PATH", t.TempDir())
	_, _, err := scanned(t, dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "git does not answer")
	assert.Contains(t, err.Error(), "executable file not found")
}

// The same when git refuses the directory for its owner. The machine's own git
// config is left out: it may trust every directory.
func TestWorkTreeGitRefusesIsNotSearched(t *testing.T) {
	dir := tree(t, true)
	bin := t.TempDir()
	real, err := exec.LookPath("git")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"),
		[]byte("#!/bin/sh\nGIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TEST_ASSUME_DIFFERENT_OWNER=1 exec "+real+" \"$@\"\n"), 0o700)) // #nosec G306 -- a program.
	t.Setenv("PATH", bin)
	_, _, err = scanned(t, dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "safe.directory")
}

// A plain directory honours what its repositories exclude in .git/info, and
// says that they were read as directories.
func TestRepositoryInAPlainDirectory(t *testing.T) {
	outer := t.TempDir()
	inner := filepath.Join(outer, "repo")
	write(t, inner, "private.md", "x\n")
	write(t, inner, "open.md", "x\n")
	gitRun(t, inner, "init", "-q")
	write(t, inner, ".git/info/exclude", "private.md\n")
	st, got, err := scanned(t, outer)
	require.NoError(t, err)
	assert.Equal(t, []string{"repo/open.md"}, got)
	assert.Equal(t, 1, st.Inner)
}

// An ignore file named in the caller's own git configuration counts, wherever
// that configuration is.
func TestCallersGitConfigurationCounts(t *testing.T) {
	dir, conf := tree(t, true), t.TempDir()
	write(t, conf, "ignore", "private.md\n")
	write(t, conf, "gitconfig", "[core]\n\texcludesFile = "+filepath.Join(conf, "ignore")+"\n")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(conf, "gitconfig"))
	assert.NotContains(t, paths(t, dir), "private.md")
}
