// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const validMemo = `---
id: mem_valid01
source_kind: user_note
created_at: 2026-05-01T09:00:00Z
scope: project
memory_type: fact
sensitivity: internal
entities: [sam]
topics: [testing]
confidence: 0.8
importance: 0.5
status: active
---
## Heading
Body content here.`

func TestParseMemoBytes_Valid(t *testing.T) {
	fm, body, issue := parseMemoBytes([]byte(validMemo), "valid.memo.md")
	require.Nil(t, issue)
	require.NotNil(t, fm)
	assert.Equal(t, "mem_valid01", fm.ID)
	assert.Equal(t, Scope("project"), fm.Scope)
	assert.False(t, fm.IngestedAt.IsZero(), "IngestedAt stamped")
	assert.Contains(t, body, "Body content here.")
	assert.NotContains(t, body, "---", "front-matter stripped")
}

func TestParseMemoBytes_Malformed(t *testing.T) {
	cases := map[string]string{
		"missing_fence":    "id: mem_x\nno fences here",
		"unterminated":     "---\nid: mem_x\nscope: project",
		"invalid_yaml":     "---\nid: [unclosed\n---\nbody",
		"missing_required": "---\nid: mem_x\nsource_kind: user_note\ncreated_at: 2026-05-01T09:00:00Z\nmemory_type: fact\nsensitivity: internal\nstatus: active\n---\nbody", // no scope
		"bad_enum":         "---\nid: mem_x\nsource_kind: user_note\ncreated_at: 2026-05-01T09:00:00Z\nscope: project\nmemory_type: nonsense\nsensitivity: internal\nstatus: active\n---\nbody",
		"bad_id_prefix":    "---\nid: xyz_123\nsource_kind: user_note\ncreated_at: 2026-05-01T09:00:00Z\nscope: project\nmemory_type: fact\nsensitivity: internal\nstatus: active\n---\nbody",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			fm, _, issue := parseMemoBytes([]byte(content), name)
			assert.Nil(t, fm)
			require.NotNil(t, issue, "malformed memo must produce an issue, never silent")
			assert.NotEmpty(t, issue.Detail)
		})
	}
}

func TestParseMemoBytes_EmptyFrontmatterReportsRequiredFields(t *testing.T) {
	// Empty FM block should parse (not "unterminated") then fail required-field
	// validation with a useful field, never silently pass.
	fm, _, issue := parseMemoBytes([]byte("---\n---\nbody"), "empty.memo.md")
	assert.Nil(t, fm)
	require.NotNil(t, issue)
	assert.NotContains(t, issue.Detail, "unterminated", "empty block ≠ unterminated")
}

func TestSplitFrontmatter_CRLFAndBOM(t *testing.T) {
	raw := []byte("\ufeff---\r\nid: mem_x\r\n---\r\nbody line")
	fmBytes, body, ok := splitFrontmatter(raw)
	require.True(t, ok)
	assert.Contains(t, string(fmBytes), "id: mem_x")
	assert.Equal(t, "body line", body)
}
