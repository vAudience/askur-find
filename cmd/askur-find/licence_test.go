// SPDX-License-Identifier: AGPL-3.0-only

package main

// The licence of what askur-find is built from: every module has to fit AGPL-3.0, and
// THIRD_PARTY.md has to carry its notice. Write the file anew after a change of
// dependencies: go test ./cmd/askur-find -run ThirdParty -update

import (
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "write THIRD_PARTY.md anew")

const (
	repoTop     = "../.."
	thirdParty  = "THIRD_PARTY.md"
	spdxLine    = "// SPDX-License-Identifier: AGPL-3.0-only\n"
	moduleLines = `{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}{{end}}`
)

var noticeRe = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)([.-].*)?$`)

// fits are the licences that may be combined with AGPL-3.0, and the words each
// is recognised by. A text none of them matches is looked at by a person.
var fits = []struct{ id, words string }{
	{"Apache-2.0", "Apache License"},
	{"MIT", "Permission is hereby granted, free of charge"},
	{"BSD", "Redistribution and use in source and binary forms"},
	{"ISC", "Permission to use, copy, modify, and"},
}

// Terms that do not fit, or need a person to say that they do.
var doubtful = []string{"GNU GENERAL PUBLIC LICENSE", "GNU LESSER", "Server Side Public License", "Commons Clause",
	"Business Source License", "non-commercial", "NonCommercial", "Common Development and Distribution", "Eclipse Public License"}

type module struct{ path, version, dir string }

// modules lists what the packages of pattern are built from, on every platform.
func modules(t *testing.T, args ...string) []module {
	t.Helper()
	seen := map[module]bool{}
	for _, goos := range []string{"linux", "darwin", "freebsd", "netbsd", "openbsd"} {
		cmd := exec.Command("go", append([]string{"list", "-deps", "-f", moduleLines}, args...)...)
		cmd.Dir = repoTop
		cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
		out, err := cmd.Output()
		require.NoError(t, err, "go list for %s", goos)
		for _, l := range strings.Fields(string(out)) {
			f := strings.SplitN(l, "|", 3)
			require.Len(t, f, 3, l)
			seen[module{f[0], f[1], f[2]}] = true
		}
	}
	var list []module
	for m := range seen {
		list = append(list, m)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].path < list[j].path })
	return list
}

// notices are the licence files of a module and the licences they name.
func notices(t *testing.T, m module) (ids []string, texts string) {
	t.Helper()
	entries, err := os.ReadDir(m.dir)
	require.NoError(t, err)
	var b strings.Builder
	for _, e := range entries {
		// A logo is not part of the program; a .go file is not a notice.
		if e.IsDir() || !noticeRe.MatchString(e.Name()) || strings.HasSuffix(e.Name(), ".go") || strings.Contains(e.Name(), "LOGO") {
			continue
		}
		text, err := os.ReadFile(filepath.Join(m.dir, e.Name()))
		require.NoError(t, err)
		for _, f := range fits {
			if strings.Contains(string(text), f.words) && !slices.Contains(ids, f.id) {
				ids = append(ids, f.id)
			}
		}
		for _, d := range doubtful {
			assert.NotContains(t, string(text), d, "%s %s: read it", m.path, e.Name())
		}
		b.WriteString("\n#### " + e.Name() + "\n\n~~~~text\n" + strings.TrimRight(string(text), "\n") + "\n~~~~\n")
	}
	sort.Strings(ids)
	return ids, b.String()
}

func TestThirdPartyLicencesFitAndAreListed(t *testing.T) {
	built := modules(t, "./cmd/askur-find", "./code/...", ".")
	all := modules(t, "-test", "./...")
	var table, texts, testOnly strings.Builder
	for _, m := range all {
		ids, text := notices(t, m)
		assert.NotEmpty(t, ids, "%s %s: no licence recognised", m.path, m.version)
		row := "| " + m.path + " | " + m.version + " | " + strings.Join(ids, ", ") + " |\n"
		if !slices.Contains(built, m) {
			testOnly.WriteString(row)
			continue
		}
		table.WriteString(row)
		texts.WriteString("\n### " + m.path + " " + m.version + "\n" + text)
	}
	// The Go library and runtime are in every build too.
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	require.NoError(t, err)
	golang, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(goroot)), "LICENSE"))
	require.NoError(t, err)
	texts.WriteString("\n### Go standard library and runtime\n\n~~~~text\n" + strings.TrimRight(string(golang), "\n") + "\n~~~~\n")

	const head = "| module | version | licence |\n|---|---|---|\n"
	want := "# Third-party software\n\nWritten by `go test ./cmd/askur-find -run ThirdParty -update`; do not edit.\n\n" +
		"## In the program and the library\n\n" + head + table.String() +
		"\nThe Go standard library and runtime are part of every build (BSD).\n" +
		"\n## Used by the tests only, not distributed in a build\n\n" + head + testOnly.String() +
		"\n## Notices\n" + texts.String()
	file := filepath.Join(repoTop, thirdParty)
	if *update {
		require.NoError(t, os.WriteFile(file, []byte(want), 0o644))
	}
	have, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.True(t, string(have) == want, thirdParty+" is out of date: go test ./cmd/askur-find -run ThirdParty -update")
}

func TestEverySourceFileNamesTheLicence(t *testing.T) {
	require.NoError(t, filepath.WalkDir(repoTop, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testdata" || d.Name() == ".git") {
			return fs.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		src, err := os.ReadFile(p)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(string(src), spdxLine), "%s does not begin with the SPDX line", p)
		return nil
	}))
}
