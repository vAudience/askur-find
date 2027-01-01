// SPDX-License-Identifier: AGPL-3.0-only

package visible

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// One of each kind: escape, C1 control, direction, zero width, tag, both kinds
// of variation selectors, fillers that count as letters, a joiner.
const hidden = "\x1b\u009b\u202e\u200b\U000E0041\ufe00\U000E0101\u3164\uffa0\u115f\u034f\u180b"

func TestHiddenCharactersAreRemoved(t *testing.T) {
	for _, r := range hidden {
		assert.True(t, Hidden(r), "%U", r)
		assert.Equal(t, "ab", Line("a"+string(r)+"b"), "%U", r)
	}
	assert.Equal(t, "ä 漢 한 é\t🙂", Line("ä 漢 한 é\t🙂"), "what has a shape stays")
	assert.Equal(t, "a?b", Line("a\xffb"))
	assert.Equal(t, "ab", Line("a\nb"))
	assert.Equal(t, "a\nb", Text("a\x1b\nb"+hidden))
	assert.Equal(t, "a b", Words("a\nb"))
}

func TestQuoteShowsWhatIsHidden(t *testing.T) {
	assert.Equal(t, `"a\ufe00b\U000e0101"`, Quote("a\ufe00b\U000E0101"))
	assert.Equal(t, `"a\nb"`, Name("a\nb"))
	assert.Equal(t, "a b.md", Name("a b.md"))
}

// The raw text holds nothing hidden and decodes to the value as it was.
func TestJSONKeepsTheValue(t *testing.T) {
	var b strings.Builder
	in := map[string]string{"path": "x" + hidden + "<y>"}
	require.NoError(t, WriteJSON(&b, in))
	assert.False(t, HasHidden(strings.TrimSuffix(b.String(), "\n")), b.String())
	assert.Contains(t, b.String(), `\u202e`)
	var out map[string]string
	require.NoError(t, json.Unmarshal([]byte(b.String()), &out))
	assert.Equal(t, in, out)
}
