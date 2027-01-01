// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The commands an answer names, up to the comment behind them.
var namedCommandRe = regexp.MustCompile(`(?:next: |more hits: |for this query: )(askur-find (?:open|find|map) [^(\n)]+?)(?:\)| {3}|\n|$)`)

// Every command an answer names can be typed as printed, also when the tree was
// named with --repo and the caller stands somewhere else.
func TestNamedCommandsRunAsPrinted(t *testing.T) {
	bin := t.TempDir()
	out, err := exec.Command("go", "build", "-o", filepath.Join(bin, "askur-find"), ".").CombinedOutput()
	require.NoError(t, err, string(out))

	// A directory a shell does not take as it stands.
	base := t.TempDir()
	tree := filepath.Join(base, "my repo's $HOME")
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "sub"), 0o755))
	var src strings.Builder
	src.WriteString("package p\n")
	for i := range 60 {
		src.WriteString("\n// Wombat" + strconv.Itoa(i) + " digs a burrow.\nfunc Wombat" + strconv.Itoa(i) + "() {\n\tdig()\n}\n")
	}
	require.NoError(t, os.WriteFile(filepath.Join(tree, "sub", "a.go"), []byte(src.String()), 0o600))

	elsewhere, cache := t.TempDir(), t.TempDir()
	shell := func(command string) string {
		cmd := exec.Command("sh", "-c", command)
		cmd.Dir = elsewhere
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "ASKUR_FIND_CACHE_DIR="+cache)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s: %s", command, out)
		return string(out)
	}
	rel, err := filepath.Rel(elsewhere, tree)
	require.NoError(t, err)
	for _, dir := range []string{tree, rel} {
		repo := "--repo '" + strings.ReplaceAll(dir, "'", `'\''`) + "'"
		ran := map[string]bool{}
		for _, first := range []string{
			"askur-find find wombat " + repo + " --budget 100",
			"askur-find find Wombat1 Wombat2 " + repo,
			"askur-find find digs a burrow " + repo + " --budget 150",
			"askur-find find dig " + repo + " --budget 60",
			"askur-find find nothing such anywhere " + repo,
			"askur-find open sub/a.go " + repo + " --budget 80",
			"askur-find open sub/a.go:10-20 " + repo,
			"askur-find open sub/a.go#Wombat3 " + repo,
			"askur-find map " + repo,
			"askur-find map sub/a.go " + repo + " --budget 80",
		} {
			queue := []string{first}
			for steps := 0; len(queue) > 0 && steps < 6; steps++ {
				command := queue[0]
				queue = queue[1:]
				answer := shell(command)
				assert.NotContains(t, answer, "no such rest", command)
				assert.NotContains(t, answer, "no file or handle", command)
				assert.NotContains(t, answer, "nothing under", command)
				for _, m := range namedCommandRe.FindAllStringSubmatch(answer, -1) {
					assert.Contains(t, m[1], "--repo ", "%s printed %q", command, m[1])
					if !ran[m[1]] {
						ran[m[1]] = true
						queue = append(queue, m[1])
					}
				}
			}
		}
		assert.Greater(t, len(ran), 8, "commands found in the answers")
	}
}
