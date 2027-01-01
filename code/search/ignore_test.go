// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/internal/names"
	"github.com/vAudience/askur-find/internal/visible"
)

// What .askur-findignore excludes is neither listed, found, opened nor kept in
// the index, also when git tracks it and it was indexed before the rule came.
func TestExcludedFilesAreNeitherIndexedNorListed(t *testing.T) {
	ctx := context.Background()
	for _, withGit := range []bool{true, false} {
		dir := plain(t, map[string]string{
			"kept.go":           "package a\n\nfunc KeptWombat() {}\n",
			"hidden.go":         "package a\n\nfunc HiddenWombat() {}\n",
			"private/inside.go": "package b\n\nfunc InsideWombat() {}\n",
			"private/note.md":   "# Burrow\n\nwombat secrets\n",
		})
		if withGit {
			gitRun(t, dir, "init", "-q")
			gitRun(t, dir, "add", ".")
		}
		e := open(t, dir)
		defs, err := e.ix.Named(ctx, "HiddenWombat")
		require.NoError(t, err)
		require.Len(t, defs, 1, "indexed without a rule")
		e.Close()

		write(t, dir, names.IgnoreFile, "# not for search\nhidden.go\n/private/\n")
		e = open(t, dir)
		for _, name := range []string{"HiddenWombat", "InsideWombat", "Burrow"} {
			defs, err := e.ix.Named(ctx, name)
			require.NoError(t, err)
			assert.Empty(t, defs, "%s is still in the index (git: %v)", name, withGit)
		}
		for _, answer := range []*Answer{mapped(t, e, "."), find(t, e, FindRequest{Query: "wombat"})} {
			require.NotEmpty(t, answer.Entries)
			for _, en := range answer.Entries {
				assert.Contains(t, []string{"kept.go", names.IgnoreFile}, en.Path, "git: %v", withGit)
			}
			assert.NotContains(t, answer.Render(), "hidden.go")
			assert.NotContains(t, answer.Render(), "private")
		}
		for _, p := range []string{"hidden.go", "private/inside.go"} {
			a, err := e.Open(ctx, 0, p)
			if err == nil {
				assert.NotContains(t, a.Render(), "Wombat", "%s was shown (git: %v)", p, withGit)
			}
		}
	}
}

// An answer says which rules were not applied, and that a tree is kept out as a
// whole.
func TestAnswersSayWhatRulesDid(t *testing.T) {
	dir := plain(t, map[string]string{".ignore": "[a\n", "sub/a.txt": "wombat\n"})
	for _, text := range []string{
		mapped(t, open(t, dir), ".").Render(), find(t, open(t, dir), FindRequest{Query: "wombat"}).Render(), opened(t, open(t, dir), 0, "sub/a.txt"),
	} {
		assert.Contains(t, text, "1 ignore rules were not applied")
		assert.Contains(t, text, ".ignore line 1")
	}
	write(t, dir, names.IgnoreFile, "sub/\n")
	assert.Contains(t, find(t, open(t, filepath.Join(dir, "sub")), FindRequest{Query: "wombat"}).Render(), "everything here is kept out")
}

// A path with something hidden in it is shown with the hidden part written out,
// and never stands in a command.
func TestHiddenCharactersInPathsAreShown(t *testing.T) {
	dir := plain(t, map[string]string{"a\ufe00b.txt": "wombat\n", "\u3164\u202e/c.go": "package c\n\nfunc Wombat() {}\n"})
	e := open(t, dir)
	for _, text := range []string{mapped(t, e, ".").Render(), find(t, e, FindRequest{Query: "wombat"}).Render()} {
		assert.False(t, visible.HasHidden(strings.NewReplacer("\n", "", "\t", "").Replace(text)), "%q", text)
		assert.Contains(t, text, `a\ufe00b.txt`)
		assert.Contains(t, text, `\u3164\u202e/`)
		assert.NotContains(t, text, "map \"")
	}
	a := find(t, e, FindRequest{Query: "wombat", Paths: []string{"a\ufe00b.txt"}})
	require.NotEmpty(t, a.Entries)
	assert.Equal(t, "a\ufe00b.txt", a.Entries[0].Path, "the value stays a path that can be opened")
}
