// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeEmbedServer serves an OpenAI-compatible /embeddings endpoint returning
// vectors of the configured dimension. It records the last request body.
func fakeEmbedServer(t *testing.T, dim int, failN int32) (*httptest.Server, *int32, *[]string) {
	t.Helper()
	var calls int32
	var lastInputs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) <= failN {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var req embedRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		lastInputs = req.Input
		resp := embedResponse{}
		for i := range req.Input {
			emb := make([]float32, dim)
			emb[0] = float32(i + 1) // non-zero so normalize succeeds
			resp.Data = append(resp.Data, struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			}{Index: i, Embedding: emb})
		}
		w.Header().Set(httpContentType, httpContentJSON)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls, &lastInputs
}

func newTestEmbedder(url string, dim int) EmbeddingProvider {
	return NewEmbedder(EmbeddingConfig{Provider: "vllm", Model: "test", Dimensions: dim, BaseURL: url})
}

func TestEmbedder_DocumentsBatchedAndNormalized(t *testing.T) {
	srv, _, _ := fakeEmbedServer(t, 8, 0)
	emb := newTestEmbedder(srv.URL, 8)
	vecs, err := emb.EmbedDocuments(context.Background(), []string{"a", "b", "c"})
	require.NoError(t, err)
	require.Len(t, vecs, 3)
	for _, v := range vecs {
		assert.InDelta(t, 1.0, l2Norm(v), 1e-6, "returned vectors are normalized")
	}
}

func TestEmbedder_QueryUsesInstructionPrefix(t *testing.T) {
	srv, _, lastInputs := fakeEmbedServer(t, 8, 0)
	emb := newTestEmbedder(srv.URL, 8)
	_, err := emb.EmbedQuery(context.Background(), "how to roll back")
	require.NoError(t, err)
	require.Len(t, *lastInputs, 1)
	assert.True(t, strings.HasPrefix((*lastInputs)[0], "Instruct:"), "query gets the Qwen instruction prefix")
	assert.Contains(t, (*lastInputs)[0], "how to roll back")
}

func TestEmbedder_DimensionMismatch(t *testing.T) {
	srv, _, _ := fakeEmbedServer(t, 8, 0)
	emb := newTestEmbedder(srv.URL, 16) // expect 16 but server returns 8
	_, err := emb.EmbedDocuments(context.Background(), []string{"x"})
	assert.Error(t, err, "ASKUR_FIND_DIM_MISMATCH on width mismatch")
}

func TestEmbedder_SparseIndexResponseRejected(t *testing.T) {
	// Server returns 2 entries but both at index 0 → slot 1 unfilled.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req embedRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := embedResponse{}
		for range req.Input {
			resp.Data = append(resp.Data, struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			}{Index: 0, Embedding: []float32{1, 0, 0, 0, 0, 0, 0, 0}})
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	emb := newTestEmbedder(srv.URL, 8)
	_, err := emb.EmbedDocuments(context.Background(), []string{"a", "b"})
	assert.Error(t, err, "sparse/duplicate-index response must be rejected, not stored as nil")
}

func TestEmbedder_RetriesOn5xx(t *testing.T) {
	srv, calls, _ := fakeEmbedServer(t, 8, 2) // first 2 calls 500, then OK
	emb := newTestEmbedder(srv.URL, 8)
	_, err := emb.EmbedDocuments(context.Background(), []string{"x"})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, atomic.LoadInt32(calls), int32(3), "retried past transient 5xx")
}
