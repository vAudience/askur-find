// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// lower must agree with strings.ToLower, whatever stands at the edges of its
// eight-byte steps.
func TestLowerAgreesWithToLower(t *testing.T) {
	alphabet := []string{"A", "Z", "@", "[", "a", "z", "\x00", "\x7f", "Ä", "é", "—", "İ", "Σ", "K", "\xff", "\xc3"}
	var buf []byte
	for n := range 4000 {
		var b strings.Builder
		for i := range n % 41 {
			b.WriteString(alphabet[(n*31+i*i*7+i)%len(alphabet)])
		}
		src := b.String()
		buf = lower(buf, []byte(src))
		assert.Equal(t, strings.ToLower(src), string(buf), "%q", src)
	}
}
