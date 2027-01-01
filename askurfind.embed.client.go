// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Embedder tuning + protocol constants.
const (
	embedEndpointSuffix  = "/embeddings"
	modelsEndpointSuffix = "/models"
	embedBatchSize       = 32
	embedMaxRetries      = 3
	embedRetryBaseDelay  = 250 * time.Millisecond
	embedHTTPTimeout     = 120 * time.Second
	probeHTTPTimeout     = 10 * time.Second
	embedMaxResponse     = 64 << 20 // 32 vectors take a few MB
	probeMaxResponse     = 1 << 20

	httpAuthHeader   = "Authorization"
	httpAuthBearer   = "Bearer "
	httpContentType  = "Content-Type"
	httpContentJSON  = "application/json"
	httpStatusServer = 500

	// queryInstructionTask is the Qwen3-Embedding instruction applied to QUERIES
	// only (documents are embedded raw). This query/document asymmetry is what the
	// model expects; omitting it silently degrades semantic recall.
	queryInstructionTask = "Given a search query, retrieve relevant memory passages that answer it"
)

// Embedding provider selectors with engine-level meaning (the rest select the
// built-in OpenAI-compatible client).
const (
	// EmbedProviderNone configures a lexical-only collection (no embedder).
	EmbedProviderNone = "none"
	// EmbedProviderExternal declares that the host program supplies the
	// EmbeddingProvider through OpenWithEmbedder; Open refuses it.
	EmbedProviderExternal = "external"
)

// EmbeddingProvider turns text into normalized vectors. The built-in one is the
// OpenAI-compatible HTTP client below (NewEmbedder); a host program can supply
// its own through OpenWithEmbedder, for example when the process has no network.
// A provider must return exactly one L2-normalized vector of Dimensions()
// floats per input and may implement `Probe(ctx) error` to back the embedder
// part of Collection.Health. No provider (untyped nil) makes the collection
// lexical-only. Documents and queries go through different methods, because
// some models want an instruction before a query.
type EmbeddingProvider interface {
	EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
	EmbedQuery(ctx context.Context, query string) ([]float32, error)
	Dimensions() int
}

// openAIEmbedder speaks the OpenAI-compatible /v1/embeddings protocol (covers the
// local vLLM Qwen server and OpenAI itself).
type openAIEmbedder struct {
	httpClient  *http.Client
	endpoint    string
	modelsURL   string
	model       string
	apiKey      string
	dimensions  int
	probeClient *http.Client
}

// NewEmbedder builds an EmbeddingProvider from the embedding config. The caller
// answers for the address; Open checks it.
func NewEmbedder(cfg EmbeddingConfig) EmbeddingProvider {
	// A trailing slash would yield "//embeddings", which stricter servers refuse.
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	return &openAIEmbedder{
		httpClient:  &http.Client{Timeout: embedHTTPTimeout, CheckRedirect: noRedirect},
		endpoint:    cfg.BaseURL + embedEndpointSuffix,
		modelsURL:   cfg.BaseURL + modelsEndpointSuffix,
		model:       cfg.Model,
		apiKey:      cfg.APIKey,
		dimensions:  cfg.Dimensions,
		probeClient: &http.Client{Timeout: probeHTTPTimeout, CheckRedirect: noRedirect},
	}
}

// noRedirect ends at the server that was named: a redirect would take the text
// to one that nobody agreed to.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (e *openAIEmbedder) Dimensions() int { return e.dimensions }

// Probe is the cheap embedder-availability check backing the health surface:
// GET {base_url}/models (the OpenAI-compatible listing endpoint); any 2xx = up.
// Discovered by Collection.Health via an optional interface assertion, so
// providers without a Probe (e.g. deterministic test fakes) read as always-up.
func (e *openAIEmbedder) Probe(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.modelsURL, nil)
	if err != nil {
		return wrapEmbedError(err, "build probe request")
	}
	if e.apiKey != "" {
		req.Header.Set(httpAuthHeader, httpAuthBearer+e.apiKey)
	}
	resp, err := e.probeClient.Do(req)
	if err != nil {
		return wrapEmbedError(err, "probe transport")
	}
	defer func() { _ = resp.Body.Close() }()
	// Read so that the connection can be used again.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, probeMaxResponse))
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return wrapEmbedError(fmt.Errorf("status %d", resp.StatusCode), "probe endpoint unhealthy")
	}
	return nil
}

// EmbedDocuments embeds passages raw (no instruction), batched.
func (e *openAIEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	return e.embedBatched(ctx, texts)
}

// EmbedQuery embeds a single query with the Qwen instruction prefix.
func (e *openAIEmbedder) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	vecs, err := e.embedBatched(ctx, []string{formatQuery(query)})
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

func formatQuery(query string) string {
	return "Instruct: " + queryInstructionTask + "\nQuery: " + query
}

type embedRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embedResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

// embedBatched splits inputs into batches, embeds each, normalizes, and asserts
// the pinned dimension. Output order matches input order.
func (e *openAIEmbedder) embedBatched(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += embedBatchSize {
		end := start + embedBatchSize
		if end > len(texts) {
			end = len(texts)
		}
		vecs, err := e.embedOnce(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}
	return out, nil
}

// embedOnce performs one request with bounded retry on transport / 5xx errors.
func (e *openAIEmbedder) embedOnce(ctx context.Context, batch []string) ([][]float32, error) {
	payload, err := json.Marshal(embedRequest{Model: e.model, Input: batch})
	if err != nil {
		return nil, wrapEmbedError(err, "marshal request")
	}

	var lastErr error
	for attempt := 0; attempt <= embedMaxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, wrapEmbedError(ctx.Err(), "context cancelled")
			case <-time.After(embedRetryBaseDelay * time.Duration(attempt)):
			}
		}
		vecs, retryable, err := e.doRequest(ctx, payload, len(batch))
		if err == nil {
			return vecs, nil
		}
		lastErr = err
		if !retryable {
			return nil, err
		}
	}
	return nil, wrapEmbedError(lastErr, "exhausted retries")
}

// doRequest issues one HTTP call. The bool reports whether the failure is worth
// retrying (transport error or 5xx); 4xx is a permanent client error.
func (e *openAIEmbedder) doRequest(ctx context.Context, payload []byte, want int) ([][]float32, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, false, wrapEmbedError(err, "build request")
	}
	req.Header.Set(httpContentType, httpContentJSON)
	if e.apiKey != "" {
		req.Header.Set(httpAuthHeader, httpAuthBearer+e.apiKey)
	}

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return nil, true, wrapEmbedError(err, "http transport")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, embedMaxResponse+1))
	if err != nil {
		return nil, true, wrapEmbedError(err, "read response body")
	}
	if len(body) > embedMaxResponse {
		return nil, false, wrapEmbedError(fmt.Errorf("more than %d bytes", embedMaxResponse), "response too large")
	}
	if resp.StatusCode != http.StatusOK {
		retryable := resp.StatusCode >= httpStatusServer
		return nil, retryable, wrapEmbedError(
			fmt.Errorf("status %d: %s", resp.StatusCode, truncate(string(body), 256)), "embedding endpoint error")
	}

	var parsed embedResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, false, wrapEmbedError(err, "decode response")
	}
	if len(parsed.Data) != want {
		return nil, false, wrapEmbedError(
			fmt.Errorf("expected %d embeddings, got %d", want, len(parsed.Data)), "embedding count mismatch")
	}
	return e.finalizeVectors(parsed)
}

// finalizeVectors orders by index, asserts dimension, and normalizes.
func (e *openAIEmbedder) finalizeVectors(parsed embedResponse) ([][]float32, bool, error) {
	vecs := make([][]float32, len(parsed.Data))
	for _, d := range parsed.Data {
		if d.Index < 0 || d.Index >= len(vecs) {
			return nil, false, wrapEmbedError(fmt.Errorf("embedding index %d out of range", d.Index), "bad index")
		}
		if len(d.Embedding) != e.dimensions {
			return nil, false, newDimMismatchError(strconv.Itoa(e.dimensions), strconv.Itoa(len(d.Embedding)))
		}
		v := d.Embedding
		if !normalizeInPlace(v) {
			return nil, false, wrapEmbedError(fmt.Errorf("zero-norm embedding at index %d", d.Index), "degenerate vector")
		}
		vecs[d.Index] = v
	}
	// Guard against a sparse/duplicate-index response (right count, but a slot left
	// unfilled) — an unfilled slot would silently store an empty vector, making
	// that chunk invisible to semantic search with no error.
	for i, v := range vecs {
		if v == nil {
			return nil, false, wrapEmbedError(fmt.Errorf("missing embedding at index %d", i), "sparse embedding response")
		}
	}
	return vecs, false, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
