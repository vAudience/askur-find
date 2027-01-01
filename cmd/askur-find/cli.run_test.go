// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	askurfind "github.com/vAudience/askur-find"
	"github.com/vAudience/askur-find/askurfindtest"
)

// withFakeEmbedder makes collections open with a deterministic fake embedder
// for the duration of a test.
func withFakeEmbedder(t *testing.T) {
	t.Helper()
	prev := openCollection
	openCollection = func(folder string) (*askurfind.Collection, error) {
		cfg, err := askurfind.LoadConfig(folder)
		if err != nil {
			return nil, err
		}
		return askurfind.OpenWithEmbedder(folder, askurfindtest.NewFakeEmbedder(cfg.Embedding.Dimensions))
	}
	t.Cleanup(func() { openCollection = prev })
}

// writeConfig, writeMemo and memoContent are copies of the helpers in the tests
// of package askurfind, which cannot be imported from here.
func writeConfig(t *testing.T, dir, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, askurfind.ConfigFilename), []byte(content), 0o644))
}

func writeMemo(t *testing.T, dir, name, content string) string {
	t.Helper()
	path, err := askurfindtest.WriteMemo(dir, name, content)
	require.NoError(t, err)
	return path
}

func memoContent(id, body string) string {
	return "---\nid: " + id + "\nsource_kind: user_note\ncreated_at: 2026-05-01T09:00:00Z\n" +
		"scope: project\nmemory_type: fact\nsensitivity: internal\nstatus: active\n" +
		"confidence: 0.7\nimportance: 0.5\n---\n" + body
}

// captureStdout redirects os.Stdout for the duration of fn and returns what was
// written. Tests run sequentially so the global swap is safe.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w
	fn()
	require.NoError(t, w.Close())
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return buf.String()
}

const cliTestConfig = `version: 1
collection: {name: "t", short_code: "t"}
embedding: {provider: "vllm", model: "m", dimensions: 16, base_url: "http://127.0.0.1:8000/v1", api_key: "unused-in-tests"}
chunking: {strategy: "markdown_heading", heading_levels: 3, max_chunk_chars: 2000, min_chunk_chars: 40, overlap_chars: 0}
retrieval: {default_mode: "hybrid", top_k: 10, confidence_weight: 0.3, importance_weight: 0.3}
validation: {on_unknown_field: "warn", on_malformed: "error"}
`

func setupCLIFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeConfig(t, dir, cliTestConfig)
	writeMemo(t, dir, "deploy.memo.md", memoContent("mem_deploy", "## Rollback\nrevert a broken release by pinning the previous tag"))
	writeMemo(t, dir, "coffee.memo.md", memoContent("mem_coffee", "## Beverage\ndouble espresso every morning before standup"))
	return dir
}

func TestRunCLI_IngestRetrieveListValidate(t *testing.T) {
	withFakeEmbedder(t)
	dir := setupCLIFolder(t)
	ctx := context.Background()

	// ingest
	require.Equal(t, exitOK, runCLI(ctx, []string{cmdIngest, dir, "--json"}))

	// retrieve (semantic; fake vec of identical text scores 1.0)
	out := captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{
			cmdRetrieve, dir, "--query", "double espresso every morning before standup",
			"--mode", "semantic", "--top-k", "2", "--json",
		}))
	})
	var env cliEnvelope
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.Nil(t, env.Error)
	data, _ := json.Marshal(env.Data)
	assert.Contains(t, string(data), "mem_coffee")

	// list
	require.Equal(t, exitOK, runCLI(ctx, []string{cmdList, dir, "--memory-type", "fact", "--json"}))

	// validate (clean folder → OK)
	require.Equal(t, exitOK, runCLI(ctx, []string{cmdValidate, dir, "--json"}))
}

func TestRunCLI_ValidateMalformedExitsNonZero(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, cliTestConfig)
	writeMemo(t, dir, "bad.memo.md", "---\nid: wrongprefix\n---\nbody")
	code := runCLI(context.Background(), []string{cmdValidate, dir, "--json"})
	assert.Equal(t, exitError, code, "malformed memo → non-zero exit")
}

func TestRunCLI_InitAndUsage(t *testing.T) {
	dir := t.TempDir()
	assert.Equal(t, exitOK, runCLI(context.Background(), []string{cmdInit, dir + "/mem"}))
	_, err := os.Stat(dir + "/mem/" + askurfind.ConfigFilename)
	assert.NoError(t, err, "init wrote a config")

	assert.Equal(t, exitUsage, runCLI(context.Background(), []string{"bogus"}))
	assert.Equal(t, exitUsage, runCLI(context.Background(), nil))
}

// init on a folder that has a config.
func TestRunCLI_InitExistingConfigRefusesWithPath(t *testing.T) {
	dir := t.TempDir() + "/mem"
	require.Equal(t, exitOK, runCLI(context.Background(), []string{cmdInit, dir}))
	// A second init without --force refuses.
	assert.Equal(t, exitError, runCLI(context.Background(), []string{cmdInit, dir}))
	// --force overwrites.
	assert.Equal(t, exitOK, runCLI(context.Background(), []string{cmdInit, dir, "--force"}))
}

func TestRunCLI_ListLimitZeroListsAll(t *testing.T) {
	withFakeEmbedder(t)
	dir := setupCLIFolder(t)
	ctx := context.Background()
	require.Equal(t, exitOK, runCLI(ctx, []string{cmdIngest, dir, "--json"}))

	// An explicit --limit 0 lists the entire collection.
	out := captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdList, dir, "--limit", "0", "--json"}))
	})
	var env cliEnvelope
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.Nil(t, env.Error)
	raw, _ := json.Marshal(env.Data)
	assert.Contains(t, string(raw), "mem_coffee")
	assert.Contains(t, string(raw), "mem_deploy")
}

// health, stats, backfill, tombstone and the filter flags, end to end.
func TestRunCLI_MaintenanceCommands(t *testing.T) {
	withFakeEmbedder(t)
	dir := setupCLIFolder(t)
	ctx := context.Background()
	require.Equal(t, exitOK, runCLI(ctx, []string{cmdIngest, dir, "--json"}))

	// health: two-axis report, exit 0 when healthy.
	out := captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdHealth, dir, "--json"}))
	})
	assert.Contains(t, out, `"index_ok":true`)

	// stats: per-subpath rows.
	out = captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdStats, dir, "--json"}))
	})
	assert.Contains(t, out, `"memos":2`)

	// backfill: nothing pending with a working embedder → 0, exit 0.
	require.Equal(t, exitOK, runCLI(ctx, []string{cmdBackfill, dir, "--json"}))

	// tombstone by memo id, then verify default list excludes it.
	require.Equal(t, exitOK, runCLI(ctx, []string{cmdTombstone, dir, "--memo-ids", "mem_coffee", "--json"}))
	out = captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdList, dir, "--json"}))
	})
	assert.NotContains(t, out, "mem_coffee")
	assert.Contains(t, out, "mem_deploy")

	// Filter flags (sub-directory on the root = no hits).
	require.Equal(t, exitOK, runCLI(ctx, []string{cmdList, dir, "--outcome", "success", "--subpath", "nosuchdir", "--json"}))
}

// Human (non-JSON) output paths for the lifecycle commands.
func TestRunCLI_MaintenanceHumanOutput(t *testing.T) {
	withFakeEmbedder(t)
	dir := setupCLIFolder(t)
	ctx := context.Background()
	require.Equal(t, exitOK, runCLI(ctx, []string{cmdIngest, dir}))

	out := captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdHealth, dir}))
	})
	assert.Contains(t, out, "index=ok")

	out = captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdStats, dir}))
	})
	assert.Contains(t, out, "memos=")

	out = captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdBackfill, dir}))
	})
	assert.Contains(t, out, "backfilled")

	out = captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdTombstone, dir, "--memo-ids", "mem_deploy"}))
	})
	assert.Contains(t, out, "tombstoned")

	// Human retrieve summary (summarizeResults + capText).
	out = captureStdout(t, func() {
		runCLI(ctx, []string{cmdRetrieve, dir, "--query", "double espresso every morning before standup", "--mode", "lexical"})
	})
	assert.Contains(t, out, "mem_coffee")
}
