// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestErrorConstructors_AllNonNilWithMessage(t *testing.T) {
	base := errors.New("boom")
	errs := []error{
		newConfigInvalidError(base, "detail"),
		newConfigInvalidError(nil, "cross-field"),
		newMemoMalformedError("p", "f", "d"),
		wrapMemoUnreadableError(base, "p"),
		wrapChunkError(base, "p"),
		wrapEmbedError(base, "d"),
		newDimMismatchError("1024", "8"),
		wrapStoreError(base, "d"),
		newModeUnsupportedError("chain"),
		wrapFolderInvalidError(base, "f"),
	}
	for i, err := range errs {
		require.Error(t, err, "constructor %d", i)
		assert.NotEmpty(t, err.Error())
	}
}

func TestPrefixedIDs(t *testing.T) {
	assert.True(t, strings.HasPrefix(NewMemoID(), MemoIDPrefix))
	assert.True(t, strings.HasPrefix(NewChunkID(), ChunkIDPrefix))
	assert.NotEqual(t, NewMemoID(), NewMemoID(), "ids are unique")
}

func TestNewLogger_FormatsAndLevels(t *testing.T) {
	assert.NotNil(t, NewLogger(LogFormatJSON, LogLevelInfo, "inst"))
	assert.NotNil(t, NewLogger(LogFormatConsole, LogLevelDebug, "inst"))
	assert.Equal(t, "warn", strings.ToLower(parseLogLevel("warn").String()))
	assert.Equal(t, "error", strings.ToLower(parseLogLevel("error").String()))
	assert.Equal(t, "info", strings.ToLower(parseLogLevel("bogus").String()), "unknown → info")
}

func TestEnumStringConverters(t *testing.T) {
	assert.Equal(t, []string{"confidential"}, sensitivityStrings([]Sensitivity{SensitivityConfidential}))
	assert.Equal(t, []string{"project", "global"}, scopeStrings([]Scope{ScopeProject, ScopeGlobal}))
	assert.Equal(t, []string{"fact"}, memoryTypeStrings([]MemoryType{MemoryTypeFact}))
	assert.Equal(t, []string{"active"}, statusStrings([]MemoStatus{MemoStatusActive}))
}

func TestParseMemoFile_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := writeMemo(t, dir, "m.memo.md", validMemo)
	parsed, issue, err := ParseMemoFile(path)
	require.NoError(t, err)
	require.Nil(t, issue)
	assert.Equal(t, "mem_valid01", parsed.Frontmatter.ID)

	_, _, err = ParseMemoFile(dir + "/does-not-exist.memo.md")
	assert.Error(t, err, "unreadable file → error")
}

func TestEmbedderDimensions(t *testing.T) {
	e := NewEmbedder(EmbeddingConfig{Dimensions: 1024, BaseURL: "http://x/v1"})
	assert.Equal(t, 1024, e.Dimensions())
}

func TestBatchStringsAndPlaceholders(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e"}
	batches := batchStrings(ids, 2)
	require.Len(t, batches, 3)
	assert.Equal(t, []string{"e"}, batches[2])
	assert.Equal(t, "?,?,?", repeatPlaceholders(3))
	assert.Equal(t, "", repeatPlaceholders(0))
}

func TestJSONArrayRoundTrip(t *testing.T) {
	assert.Equal(t, []string{"x", "y"}, parseJSONArray(jsonArray([]string{"x", "y"})))
	assert.Nil(t, parseJSONArray(jsonArray(nil)))
	assert.Equal(t, map[string]string{"k": "v"}, parseJSONMap(jsonMap(map[string]string{"k": "v"})))
}
