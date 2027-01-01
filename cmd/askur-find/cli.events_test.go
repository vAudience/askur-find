// SPDX-License-Identifier: AGPL-3.0-only

package main

// Event logs on the command line: ingest, filters and provenance, segments and
// their deletion, exit code of a refusal. The lexical-only config needs no fake
// embedder and no network.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	askurfind "github.com/vAudience/askur-find"
)

const cliEventsConfig = `version: 1
collection: {name: "ev", short_code: "ev"}
embedding: {provider: "none"}
chunking: {strategy: "markdown_heading", heading_levels: 3, max_chunk_chars: 2000, min_chunk_chars: 40, overlap_chars: 0}
retrieval: {default_mode: "lexical", top_k: 10}
events: {enabled: true}
validation: {on_unknown_field: "warn", on_malformed: "error"}
`

const cliEventFixture = "../../testdata/events/2026-10-26.jsonl"

func setupCLIEvents(t *testing.T) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	writeConfig(t, dir, cliEventsConfig)
	raw, err := os.ReadFile(cliEventFixture)
	require.NoError(t, err)
	path = filepath.Join(dir, "2026-10-26.jsonl")
	require.NoError(t, os.WriteFile(path, raw, 0o644))
	return dir, path
}

func decodeResults(t *testing.T, out string) []resultDTO {
	t.Helper()
	var env struct {
		Data  []resultDTO `json:"data"`
		Error *cliError   `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	require.Nil(t, env.Error)
	return env.Data
}

func TestRunCLI_EventsIngestRetrieveSegments(t *testing.T) {
	dir, _ := setupCLIEvents(t)
	ctx := context.Background()

	out := captureStdout(t, func() { require.Equal(t, exitOK, runCLI(ctx, []string{cmdIngest, dir})) })
	assert.Contains(t, out, "events: files=1 ingested=8")

	// Event filters + provenance on every result.
	out = captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdRetrieve, dir, "--query", "Berlin", "--doc-kind", "event",
			"--exclude-trust-tier", "unknown,hostile", "--untrusted-in", "false", "--json"}))
	})
	res := decodeResults(t, out)
	require.NotEmpty(t, res)
	for _, r := range res {
		assert.Equal(t, string(askurfind.DocKindEvent), r.DocKind)
		require.NotNil(t, r.Event)
		assert.False(t, r.Event.Taint.UntrustedIn)
		assert.NotEqual(t, askurfind.TrustTierUnknown, r.Event.TrustTier)
		assert.NotEqual(t, askurfind.TrustTierHostile, r.Event.TrustTier)
	}

	// Default doc kind is memo: no events without --doc-kind.
	out = captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdRetrieve, dir, "--query", "Berlin", "--json"}))
	})
	assert.Empty(t, decodeResults(t, out))

	// list with the remaining event flags + human provenance rendering.
	out = captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdList, dir, "--doc-kind", "event", "--event-kind", "in",
			"--role", "user", "--channel", "email", "--source-prefix", "email:", "--sender", "vendor",
			"--trust-tier", "unknown", "--sensitive-in", "false", "--thread", "thr_invoice",
			"--segment", "2026-10-26", "--ts-from", "2026-10-26T08:00:00Z", "--ts-to", "2026-10-26T23:00:00Z"}))
	})
	assert.Contains(t, out, "evt_d1e003")
	assert.Contains(t, out, "tier=unknown untrusted_in=true")

	// Bad flag values are usage errors, never "no constraint".
	assert.Equal(t, exitUsage, runCLI(ctx, []string{cmdList, dir, "--untrusted-in", "maybe"}))
	assert.Equal(t, exitUsage, runCLI(ctx, []string{cmdRetrieve, dir, "--query", "x", "--ts-from", "yesterday"}))
	assert.Equal(t, exitUsage, runCLI(ctx, []string{cmdList, dir, "--sensitive-in", "x"}))
	assert.Equal(t, exitUsage, runCLI(ctx, []string{cmdList, dir, "--ts-to", "x"}))
	assert.Equal(t, exitUsage, runCLI(ctx, []string{cmdList, dir, "--doc-kind", "events"}))

	// segments: state + human summary.
	out = captureStdout(t, func() { require.Equal(t, exitOK, runCLI(ctx, []string{cmdSegments, dir, "--json"})) })
	assert.Contains(t, out, `"segment":"2026-10-26"`)
	assert.Contains(t, out, `"prefix_sha256"`)
	out = captureStdout(t, func() { require.Equal(t, exitOK, runCLI(ctx, []string{cmdSegments, dir})) })
	assert.Contains(t, out, "1 segment(s)")

	// stats shows events.
	out = captureStdout(t, func() { require.Equal(t, exitOK, runCLI(ctx, []string{cmdStats, dir})) })
	assert.Contains(t, out, "events=8")

	// segment-delete (+ compact) empties it.
	assert.Equal(t, exitUsage, runCLI(ctx, []string{cmdSegmentDelete, dir}))
	out = captureStdout(t, func() {
		require.Equal(t, exitOK, runCLI(ctx, []string{cmdSegmentDelete, dir, "--segments", "2026-10-26", "--compact"}))
	})
	assert.Contains(t, out, "deleted_segments=1 compacted=true")
	out = captureStdout(t, func() { require.Equal(t, exitOK, runCLI(ctx, []string{cmdSegments, dir})) })
	assert.Contains(t, out, segmentsEmpty)
}

func TestRunCLI_EventsRefusalAndIssuesExitNonZero(t *testing.T) {
	dir, path := setupCLIEvents(t)
	ctx := context.Background()
	require.Equal(t, exitOK, runCLI(ctx, []string{cmdIngest, dir, "--json"}))

	// A malformed appended line → issue → exit 1 under on_malformed: error.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = f.WriteString("{not json\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	out := captureStdout(t, func() { assert.Equal(t, exitError, runCLI(ctx, []string{cmdIngest, dir})) })
	assert.Contains(t, out, "EVENT_ERROR "+path+":10 [json]")
	out = captureStdout(t, func() { require.Equal(t, exitOK, runCLI(ctx, []string{cmdSegments, dir})) })
	assert.Contains(t, out, "ERROR line 10")

	// Rewriting the indexed prefix → REFUSED, always exit 1.
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(raw), "Friday", "Monday", 1)), 0o644))
	out = captureStdout(t, func() { assert.Equal(t, exitError, runCLI(ctx, []string{cmdReconcile, dir})) })
	assert.Contains(t, out, "REFUSED "+path)
	assert.Contains(t, out, askurfind.ErrCodeSegmentPrefixChanged)
}
