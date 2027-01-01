// SPDX-License-Identifier: AGPL-3.0-only

package index

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWords(t *testing.T) {
	assert.Equal(t, []string{"parse", "http", "header", "v2"}, Words("parseHTTPHeader_v2"))
	assert.Equal(t, []string{"per", "user", "limiter"}, Words("perUserLimiter"))
	assert.Equal(t, []string{"max", "keys"}, Words("MAX_KEYS"))
}
