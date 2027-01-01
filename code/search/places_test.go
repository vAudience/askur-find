// SPDX-License-Identifier: AGPL-3.0-only

package search

// One place with many names costs what one place costs.

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Many names over one long declaration all span the same lines: that place is
// looked at once, not once per name.
func TestOnePlaceWithManyNamesCostsOnce(t *testing.T) {
	var b strings.Builder
	b.WriteString("package p\n\nvar (\n")
	for i := range 2000 {
		fmt.Fprintf(&b, "n%d,\n", i)
	}
	b.WriteString("zebraCrossing = []string{\n")
	for b.Len() < 500_000 {
		b.WriteString("\"alpha beta\",\n")
	}
	b.WriteString("}\n)\n")
	e := open(t, plain(t, map[string]string{"a.go": b.String()}))
	// Each case would copy or scan 1 GB if every name paid for the whole place.
	allocated := func(run func() (*Answer, error)) (*Answer, uint64) {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		a, err := run()
		require.NoError(t, err)
		runtime.ReadMemStats(&after)
		return a, after.TotalAlloc - before.TotalAlloc
	}
	ctx := context.Background()

	a, n := allocated(func() (*Answer, error) { return e.Map(ctx, "a.go", 0) })
	assert.Less(t, n, uint64(200<<20), "map")
	assert.NotEmpty(t, a.Entries)

	words := find(t, e, FindRequest{Query: "alpha beta"})
	assert.NotContains(t, words.Render(), "too much here to rank all of it", "one place, not thousands")
	require.NotEmpty(t, words.Entries)

	// The names still count for the place they share.
	byName := find(t, e, FindRequest{Query: "zebra crossing"})
	require.NotEmpty(t, byName.Entries)
	assert.Equal(t, "a.go", byName.Entries[0].Path)
}

// A name declared many times over one place opens that place once.
func TestRepeatedNameOverOnePlaceOpensOnce(t *testing.T) {
	src := "package p\n\nvar (\n" + strings.Repeat("x,\n", 2000) + "y = 1\n)\n"
	e := open(t, plain(t, map[string]string{"a.go": src}))
	a, err := e.Open(context.Background(), 0, "a.go#x")
	require.NoError(t, err)
	assert.Less(t, a.Omitted, 2100, "the same lines were queued again and again")
}

// --path narrows what is ranked also in a tree with more definitions than one
// call holds.
func TestNarrowingReachesBeyondTheDefinitionLimit(t *testing.T) {
	body := "package p\n" + strings.Repeat("func F() {}\n", 5000)
	files := map[string]string{"z/z.go": "package p\n\nfunc WombatBurrow() {}\n"}
	for i := range 121 {
		files["c"+itoa(100+i)+".go"] = body
	}
	e := open(t, plain(t, files))
	a := find(t, e, FindRequest{Query: "wombat burrow", Paths: []string{"z"}})
	require.NotEmpty(t, a.Entries)
	assert.Contains(t, a.Entries[0].Text, "func WombatBurrow")
	assert.NotContains(t, a.Render(), "too much here")
}

// An ignore rule for a directory also silences the note about a repository there.
func TestIgnoredNestedRepositoryIsNotNamed(t *testing.T) {
	dir := fixture(t)
	write(t, dir, "tools/own/in.txt", "wombat\n")
	gitRun(t, dir+"/tools/own", "init", "-q")
	write(t, dir, ".askur-findignore", "tools/own/\n")
	assert.NotContains(t, find(t, open(t, dir), FindRequest{Query: "wombat"}).Render(), "nested")
}

// "#" and ":" may be part of a file's name.
func TestFileNamesWithReferenceSigns(t *testing.T) {
	e := open(t, plain(t, map[string]string{
		"a#b:3.md": "# Burrow\n\nwombat\n", "c#d.go": "package c\n\nfunc Dig() {}\n", "e.go": "package e\n\nfunc Dig() {}\n",
	}))
	assert.Contains(t, opened(t, e, 0, "a#b:3.md"), "3\twombat")
	assert.Contains(t, opened(t, e, 0, "a#b:3.md:3-3"), "3\twombat")
	assert.Contains(t, opened(t, e, 0, "a#b:3.md#Burrow"), "1\t# Burrow")
	assert.Contains(t, opened(t, e, 0, "c#d.go#Dig"), "3\tfunc Dig")
	assert.Contains(t, opened(t, e, 0, "e.go#Dig"), "3\tfunc Dig")
	assert.Contains(t, opened(t, e, 0, "e.go:3-3"), "3\tfunc Dig")
}
