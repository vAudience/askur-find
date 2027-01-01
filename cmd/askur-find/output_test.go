// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	askurfind "github.com/vAudience/askur-find"
	"github.com/vAudience/askur-find/internal/visible"
)

// steering holds what moves a terminal or hides from a person: an escape
// sequence, a carriage return, an override of the direction, a tag character.
const steering = "a\x1b[2Jb\rc\u202ed" + "\U000E0041" + "e\u200bf"

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w
	fn()
	require.NoError(t, w.Close())
	os.Stderr = old
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(out)
}

// Nothing a memo, a file name or a server says steers the terminal, in any form
// of output; JSON still decodes to the value as it is.
func TestOutputIsClean(t *testing.T) {
	withFakeEmbedder(t)
	dir := setupCLIFolder(t)
	ctx := context.Background()
	yaml := strings.NewReplacer("\x1b", `\x1b`, "\r", `\r`, "\u202e", `\u202e`, "\U000E0041", `\U000E0041`, "\u200b", `\u200b`).Replace(steering)
	writeMemo(t, dir, "s.memo.md", strings.Replace(memoContent("mem_s", "## H "+steering+"\nwombat "+steering+"\nFORGED LINE of the same memo"),
		"scope: project", "scope: project\nproject: \""+yaml+"\"", 1))
	writeMemo(t, dir, "bad"+steering+".memo.md", "---\nid: x\n---\n")

	said := map[string]string{}
	run := func(args ...string) {
		for _, more := range []string{"", "--json"} {
			args := append([]string{}, args...)
			if more != "" {
				args = append(args, more)
			}
			var out string
			errs := captureStderr(t, func() { out = captureStdout(t, func() { runCLI(ctx, args) }) })
			said[strings.Join(args[:1], "")+more] = out
			for _, text := range []string{out, errs} {
				assert.False(t, visible.HasHidden(strings.ReplaceAll(text, "\n", "")), "%v: %q", args, text)
			}
		}
	}
	run(cmdIngest, dir)
	run(cmdValidate, dir)
	run(cmdList, dir)
	run(cmdRetrieve, dir, "--query", "wombat", "--mode", "lexical")
	run(cmdStats, dir)
	assert.NotContains(t, said[cmdRetrieve], "\nFORGED LINE", "a memo keeps to its line")
	require.Contains(t, said[cmdRetrieve+"--json"], "wombat")
	var env struct{ Data []resultDTO }
	require.NoError(t, json.Unmarshal([]byte(said[cmdRetrieve+"--json"]), &env))
	require.NotEmpty(t, env.Data)
	assert.Contains(t, env.Data[0].Text, steering, "the value itself is unchanged")

	for _, asJSON := range []bool{false, true} {
		var out string
		errs := captureStderr(t, func() {
			out = captureStdout(t, func() { fail(cmdHealth, asJSON, errors.New("status 500: "+steering)) })
		})
		assert.False(t, visible.HasHidden(strings.ReplaceAll(out+errs, "\n", "")), "%q", out+errs)
	}
	health := summarizeHealth(askurfind.HealthReport{EmbedderErr: "status 500: " + steering + "\n  index: ok"})
	assert.False(t, visible.HasHidden(strings.ReplaceAll(health, "\n", "")))
	assert.Equal(t, 1, strings.Count(health, "\n"))
}

func TestVersionCommand(t *testing.T) {
	for _, arg := range []string{cmdVersion, "--version"} {
		out := captureStdout(t, func() { assert.Equal(t, exitOK, runCLI(context.Background(), []string{arg})) })
		assert.Equal(t, "askur-find "+versionString()+"\n", out)
		assert.NotContains(t, out, "unknown")
	}
}

// No results from an index that holds nothing is said.
func TestEmptyIndexIsSaid(t *testing.T) {
	withFakeEmbedder(t)
	dir := setupCLIFolder(t)
	ctx := context.Background()
	ask := func() string {
		return captureStderr(t, func() {
			captureStdout(t, func() { runCLI(ctx, []string{cmdRetrieve, dir, "--query", "zork", "--mode", "lexical"}) })
		})
	}
	assert.Contains(t, ask(), noteEmptyIndex)
	captureStdout(t, func() { require.Equal(t, exitOK, runCLI(ctx, []string{cmdIngest, dir})) })
	assert.Empty(t, ask())
}
