// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import "math"

// zeroNormEpsilon is the threshold below which a vector's L2 norm is treated as
// zero (un-normalizable / degenerate embedding).
const zeroNormEpsilon = 1e-12

// dot is the inner product of two equal-length vectors. For L2-normalized
// vectors (which askur-find always stores), dot == cosine similarity.
func dot(a, b []float32) float64 {
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

// l2Norm is the Euclidean norm.
func l2Norm(v []float32) float64 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	return math.Sqrt(sum)
}

// normalizeInPlace L2-normalizes v. Returns false (leaving v untouched) if v is a
// zero/degenerate vector, so callers never divide by ~0 and produce NaNs.
func normalizeInPlace(v []float32) bool {
	n := l2Norm(v)
	if n < zeroNormEpsilon {
		return false
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / n)
	}
	return true
}
