// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/code/index"
	"github.com/vAudience/askur-find/code/search"
)

const outsideWord = "OUTSIDE_MARKER"

// fixture is a root with a definition and, beside it, a file that must never be
// served, linked to from inside in every way.
func fixture(t *testing.T) (root, outside string) {
	t.Helper()
	t.Setenv(index.EnvCacheDir, t.TempDir())
	base := t.TempDir()
	root, outside = filepath.Join(base, "root"), filepath.Join(base, "outside")
	write := func(p, text string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
	}
	write(filepath.Join(root, "a.go"), "package a\n\n// Greet says hello.\nfunc Greet() {}\n")
	write(filepath.Join(root, "sub", "b.go"), "package sub\n\nfunc Inner() {}\n")
	write(filepath.Join(outside, "b.go"), "package sub\n\nfunc "+outsideWord+"() {}\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		require.NoError(t, cmd.Run())
	}
	// A tracked directory swapped for a link out, and two plain links out.
	require.NoError(t, os.RemoveAll(filepath.Join(root, "sub")))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "sub")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "b.go"), filepath.Join(root, "link.go")))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "linkdir")))
	return root, outside
}

// talk sends the lines to a server of root and returns its replies.
func talk(t *testing.T, root string, lines ...string) []map[string]any {
	t.Helper()
	srv, err := New(context.Background(), "test", []string{root})
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, srv.Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out))
	var replies []map[string]any
	dec := json.NewDecoder(&out)
	for dec.More() {
		var m map[string]any
		require.NoError(t, dec.Decode(&m))
		replies = append(replies, m)
	}
	return replies
}

func callLine(id int, tool string, args any) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args}})
	return string(b)
}

// result is the text of a tool reply and whether it is an error.
func result(t *testing.T, m map[string]any) (string, bool) {
	t.Helper()
	r, ok := m["result"].(map[string]any)
	require.True(t, ok, "%v", m)
	return r["content"].([]any)[0].(map[string]any)["text"].(string), r["isError"].(bool)
}

func TestSessionAndThreeTools(t *testing.T) {
	root, _ := fixture(t)
	got := talk(t, root,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		callLine(3, toolFind, map[string]any{"queries": []string{"Greet"}}),
		callLine(4, toolOpen, map[string]any{"refs": []string{"a.go#Greet"}}),
		callLine(5, toolMap, map[string]any{}),
	)
	require.Len(t, got, 5, "a notification gets no reply")
	assert.Equal(t, "2025-06-18", got[0]["result"].(map[string]any)["protocolVersion"])
	assert.Len(t, got[1]["result"].(map[string]any)["tools"], len(toolNames))
	for _, m := range got[2:] {
		text, failed := result(t, m)
		assert.False(t, failed, text)
		assert.Contains(t, text, "Greet")
	}
}

func TestNothingOutsideTheRootIsServed(t *testing.T) {
	root, outside := fixture(t)
	refs := []string{
		filepath.Join(outside, "b.go"), "../outside/b.go", "a.go/../../outside/b.go", "sub/b.go", "sub/b.go:1-3",
		"sub/b.go#" + outsideWord, "link.go", "link.go:1-3", "linkdir/b.go", "/etc/passwd", "../../../../etc/passwd",
	}
	var lines []string
	for i, ref := range refs {
		lines = append(lines, callLine(i, toolOpen, map[string]any{"refs": []string{ref}}))
	}
	for i, target := range []string{outside, "..", "sub", "linkdir", "/"} {
		lines = append(lines, callLine(100+i, toolMap, map[string]any{"path": target}))
	}
	lines = append(lines,
		callLine(200, toolFind, map[string]any{"queries": []string{outsideWord}}),
		callLine(201, toolFind, map[string]any{"queries": []string{"func outside marker"}, "path": "../outside"}),
		callLine(202, toolFind, map[string]any{"queries": []string{"Greet"}, "since": "--output=" + filepath.Join(outside, "written")}),
		callLine(203, toolFind, map[string]any{"queries": []string{"Greet"}, "repo": outside}),
	)
	got := talk(t, root, lines...)
	require.Len(t, got, len(lines))
	for i, m := range got {
		text, _ := result(t, m)
		assert.NotContains(t, text, "func "+outsideWord, lines[i])
		assert.NotContains(t, text, "root:x:", lines[i])
		assert.NotContains(t, text, "func Inner", lines[i])
	}
	assert.NoFileExists(t, filepath.Join(outside, "written"))
}

func TestHugeAndMalformedInputGetsAnError(t *testing.T) {
	root, _ := fixture(t)
	huge := strings.Repeat("x", search.MaxArgBytes+1)
	many := make([]string, search.MaxRefs+1)
	for i := range many {
		many[i] = "a.go"
	}
	ranges := "a.go:" + strings.Repeat("1-4,", 200) + "1"
	for name, args := range map[string]struct {
		tool string
		args any
	}{
		"long query":    {toolFind, map[string]any{"queries": []string{huge}}},
		"many queries":  {toolFind, map[string]any{"queries": many}},
		"long path":     {toolMap, map[string]any{"path": huge}},
		"many refs":     {toolOpen, map[string]any{"refs": many}},
		"long more":     {toolOpen, map[string]any{"more": huge}},
		"wrong type":    {toolFind, map[string]any{"queries": 7}},
		"unknown field": {toolFind, map[string]any{"queries": []string{"a"}, "command": "id"}},
		"no queries":    {toolFind, map[string]any{}},
		"not an object": {toolOpen, "refs"},
	} {
		text, failed := result(t, talk(t, root, callLine(1, args.tool, args.args))[0])
		assert.True(t, failed, name+": "+text)
		assert.Less(t, len(text), 400, name)
	}
	// Ranges are cut, and a budget beyond the ceiling is not honoured.
	text, failed := result(t, talk(t, root, callLine(1, toolOpen, map[string]any{"refs": []string{ranges}, "budget": 1 << 40}))[0])
	assert.False(t, failed)
	assert.Less(t, len(text), search.MaxBudget*4+1000)
	assert.Contains(t, text, "line ranges")

	got := talk(t, root,
		`{"jsonrpc":"2.0","id":1,`, "\x00\xff\xfe", `[]`, `"hello"`, `{"id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":{"a":1},"method":"ping"}`,
		`{"jsonrpc":"2.0","id":"`+strings.Repeat("i", MaxIDBytes)+`","method":"ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"file:///etc/passwd"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"exec"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":7}`,
		strings.Repeat("[", 100_000),
		`{"jsonrpc":"2.0","id":5,"method":"ping","params":"`+strings.Repeat("y", maxMessage*3)+`"}`,
		`{"jsonrpc":"2.0","id":6,"method":"ping"}`,
	)
	require.Len(t, got, 13)
	for i, m := range got[:12] {
		assert.NotNil(t, m["error"], strconv.Itoa(i))
	}
	assert.Equal(t, float64(6), got[12]["id"], "the server goes on after all of it")
}

// The descriptions are read by the model in every session.
func TestToolDescriptionsStaySmall(t *testing.T) {
	root, _ := fixture(t)
	srv, err := New(context.Background(), "test", []string{root})
	require.NoError(t, err)
	b, err := json.Marshal(srv.tools())
	require.NoError(t, err)
	t.Logf("tools/list: %d bytes, about %d tokens", len(b), len(b)/4)
	assert.Less(t, len(b), 2000)
}

// A call that named its root gets follow-up calls that name it too.
func TestSuggestedCallsKeepTheRoot(t *testing.T) {
	root, _ := fixture(t)
	srv, err := New(context.Background(), "test", []string{root})
	require.NoError(t, err)
	named, err := srv.call(context.Background(), toolMap, json.RawMessage(`{"repo":`+strconv.Quote(srv.Roots()[0])+`}`))
	require.NoError(t, err)
	assert.Contains(t, named, "next: askur-find map --repo "+srv.Roots()[0]+" ")
	plain, err := srv.call(context.Background(), toolFind, json.RawMessage(`{"queries":["zebra crossing"]}`))
	require.NoError(t, err)
	assert.Contains(t, plain, "next: askur-find find crossing")
}
