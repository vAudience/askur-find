// SPDX-License-Identifier: AGPL-3.0-only

// Package askurfindtest provides deterministic test doubles for programs that use
// askur-find. It imports only the standard library, so that the tests inside
// package askurfind can use it without an import cycle.
package askurfindtest

import (
	"context"
	"errors"
	"hash/fnv"
	"math"
	"os"
	"path/filepath"
)

const (
	memoFilePerm = 0o644
	lcgMul       = 6364136223846793005
	lcgInc       = 1442695040888963407
)

// FakeEmbedder is a deterministic embedding provider: identical text always
// yields the identical normalized vector, so a query equal to a chunk's text
// scores cosine 1.0 against it. It carries NO semantic meaning — semantic
// recall is only meaningful against a real model.
type FakeEmbedder struct{ dim int }

// NewFakeEmbedder builds a FakeEmbedder emitting dim-sized unit vectors.
func NewFakeEmbedder(dim int) *FakeEmbedder { return &FakeEmbedder{dim: dim} }

// Dimensions reports the configured vector size.
func (f *FakeEmbedder) Dimensions() int { return f.dim }

// EmbedDocuments embeds each text deterministically.
func (f *FakeEmbedder) EmbedDocuments(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = f.vec(t)
	}
	return out, nil
}

// EmbedQuery embeds the query deterministically.
func (f *FakeEmbedder) EmbedQuery(_ context.Context, query string) ([]float32, error) {
	return f.vec(query), nil
}

// vec builds a deterministic unit vector seeded by the text.
func (f *FakeEmbedder) vec(text string) []float32 {
	v := make([]float32, f.dim)
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	seed := h.Sum64()
	for i := range v {
		seed = seed*lcgMul + lcgInc // LCG
		v[i] = float32(int64(seed>>11)%2000-1000) / 1000.0
	}
	normalizeInPlace(v)
	return v
}

// normalizeInPlace L2-normalizes v. It is a copy: importing askurfind here would
// be a cycle for the tests inside that package. It has no guard against a zero
// norm, which the generated vectors never have.
func normalizeInPlace(v []float32) {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return
	}
	inv := 1 / math.Sqrt(sum)
	for i := range v {
		v[i] = float32(float64(v[i]) * inv)
	}
}

// ErrEmbedderDown is the deterministic failure returned by FailingEmbedder —
// the simulated embedder outage behind pending-embedding tests.
var ErrEmbedderDown = errors.New("askurfindtest: embedder down")

// FailingEmbedder simulates a hard embedder outage: every call fails with
// ErrEmbedderDown. It backs the pending-embeddings/backfill test scenarios
// (ingest degrades to NULL vectors instead of aborting). It deliberately has
// NO Probe method, so Collection.Health reads it as up — use a local prober
// wrapper to exercise the embedder-down health axis.
type FailingEmbedder struct{ dim int }

// NewFailingEmbedder builds a FailingEmbedder reporting dim dimensions.
func NewFailingEmbedder(dim int) *FailingEmbedder { return &FailingEmbedder{dim: dim} }

// Dimensions reports the configured vector size.
func (f *FailingEmbedder) Dimensions() int { return f.dim }

// EmbedDocuments always fails with ErrEmbedderDown.
func (f *FailingEmbedder) EmbedDocuments(_ context.Context, _ []string) ([][]float32, error) {
	return nil, ErrEmbedderDown
}

// EmbedQuery always fails with ErrEmbedderDown.
func (f *FailingEmbedder) EmbedQuery(_ context.Context, _ string) ([]float32, error) {
	return nil, ErrEmbedderDown
}

// WriteMemo writes a memo file into dir and returns its path. Errors are
// returned (not asserted) so the helper stays testing-framework-agnostic.
func WriteMemo(dir, name, content string) (string, error) {
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), memoFilePerm); err != nil {
		return "", err
	}
	return path, nil
}
