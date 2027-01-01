// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testChunkCfg() ChunkingConfig {
	return ChunkingConfig{Strategy: "markdown_heading", HeadingLevels: 3, MaxChunkChars: 2000, MinChunkChars: 40, OverlapChars: 0}
}

func TestExtractSections_HeadingPathAndJumps(t *testing.T) {
	body := "# Top\nintro\n\n## Sub A\nalpha content here that is long enough\n\n### Deep\ndeep content\n\n# Second\nsecond content"
	secs := extractSections(body, 3)
	require.NotEmpty(t, secs)
	// Find the deep section and assert its heading path skips no present ancestor.
	var deep *section
	for i := range secs {
		if len(secs[i].path) > 0 && secs[i].path[len(secs[i].path)-1] == "Deep" {
			deep = &secs[i]
		}
	}
	require.NotNil(t, deep, "deep section found")
	assert.Equal(t, []string{"Top", "Sub A", "Deep"}, deep.path)
}

func TestExtractSections_HashInCodeFenceIsNotHeading(t *testing.T) {
	body := "# Real\ntext\n\n```\n# not a heading\nshell comment\n```\nmore text"
	secs := extractSections(body, 3)
	// Only "Real" is a heading; the fenced '# not a heading' must NOT create a section.
	count := 0
	for _, s := range secs {
		for _, p := range s.path {
			if strings.Contains(p, "not a heading") {
				t.Fatalf("code-fence line treated as heading: %v", s.path)
			}
			_ = p
		}
		count++
	}
	assert.LessOrEqual(t, count, 2)
}

func TestSplitBounded_RespectsMaxAndPrefersBoundaries(t *testing.T) {
	para := strings.Repeat("word ", 100) // 500 chars
	text := para + "\n\n" + para
	parts := splitBounded(text, 120, 0)
	require.Greater(t, len(parts), 1)
	for _, p := range parts {
		assert.LessOrEqual(t, len([]rune(p)), 120, "no chunk exceeds max")
	}
}

func TestSplitBounded_OverlapNeverExceedsMax(t *testing.T) {
	text := strings.Repeat("a", 500)
	parts := splitBounded(text, 100, 30)
	require.Greater(t, len(parts), 1)
	for _, p := range parts {
		assert.LessOrEqual(t, len([]rune(p)), 100)
	}
}

func TestChunkMemo_FuseSmallAndSeqAssigned(t *testing.T) {
	parsed := &ParsedMemo{
		Frontmatter: MemoFrontmatter{ID: "mem_test01"},
		Body:        "## A\ntiny\n\n## B\n" + strings.Repeat("content ", 30),
	}
	cfg := testChunkCfg()
	chunks := ChunkMemo(parsed, cfg)
	require.NotEmpty(t, chunks)
	for i, c := range chunks {
		assert.Equal(t, i, c.Seq, "seq is sequential")
		assert.NotEmpty(t, c.ID)
		assert.True(t, strings.HasPrefix(c.ID, ChunkIDPrefix))
		assert.NotEmpty(t, c.ContentHash)
	}
}

func TestContentHash_Deterministic(t *testing.T) {
	assert.Equal(t, contentHash("hello"), contentHash("hello"))
	assert.NotEqual(t, contentHash("hello"), contentHash("world"))
}
