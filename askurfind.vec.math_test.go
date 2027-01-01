// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeInPlace_UnitVectorInvariants(t *testing.T) {
	v := []float32{3, 4} // norm 5
	ok := normalizeInPlace(v)
	require.True(t, ok)
	assert.InDelta(t, 1.0, l2Norm(v), 1e-6, "normalized vector has unit norm")
	assert.InDelta(t, 1.0, dot(v, v), 1e-6, "cos(x,x) == 1")

	neg := []float32{-v[0], -v[1]}
	assert.InDelta(t, -1.0, dot(v, neg), 1e-6, "cos(x,-x) == -1")
}

func TestNormalizeInPlace_ZeroVector(t *testing.T) {
	v := []float32{0, 0, 0}
	ok := normalizeInPlace(v)
	assert.False(t, ok, "zero vector is not normalizable")
	assert.Equal(t, []float32{0, 0, 0}, v, "left untouched (no NaNs)")
}

func TestEncodeDecodeVector_RoundTrip(t *testing.T) {
	orig := []float32{0.1, -0.2, 0.3, 1.0, -1.0}
	got, ok := decodeVector(encodeVector(orig))
	require.True(t, ok)
	assert.Equal(t, orig, got)
}

func TestDecodeVector_BadLength(t *testing.T) {
	_, ok := decodeVector([]byte{1, 2, 3}) // not a multiple of 4
	assert.False(t, ok)
}
