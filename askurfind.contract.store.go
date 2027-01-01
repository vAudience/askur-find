// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"time"
)

// Filter is the metadata predicate applied BEFORE any vector work. This is what
// makes "semantic search only over the surviving chunks" real: the MetadataStore
// resolves the filter to a candidate chunk-ID set, and the VectorStore scores the
// query ONLY against that set. Zero-value fields are ignored (no constraint).
// Range bounds are inclusive. Slice fields match ANY (OR within a field, AND
// across fields).
//
// Document kinds: DocKinds selects which kinds survive; empty means memos only,
// so a caller sees events only after asking for them. Memo fields (Scopes …
// MinImportance, Origins, Outcomes, entities and topics) constrain only memos;
// Event constrains only events; Statuses, IncludeExpired, SubpathPrefix and the
// CreatedAfter/CreatedBefore range apply to every kind (an event's created_at
// is its ts, its status is always active, it never expires).
type Filter struct {
	DocKinds      []DocKind   // empty = {memo}
	Event         EventFilter // event-only constraints (see EventFilter)
	Scopes        []Scope
	ScopeRef      string
	MemoryTypes   []MemoryType
	Sensitivities []Sensitivity
	DataOrigin    string
	Statuses      []MemoStatus // default caller policy: {active} unless overridden
	Project       string
	Origins       []string
	Outcomes      []string // chunk matches if its memo carries ANY of these outcome labels
	// SubpathPrefix limits the search to one sub-directory: "work" matches
	// "work" and "work/…", never "work-archive". "" = no constraint.
	SubpathPrefix  string
	EntitiesAny    []string // chunk matches if it carries ANY of these entities
	TopicsAny      []string
	CreatedAfter   *time.Time
	CreatedBefore  *time.Time
	IncludeExpired bool     // default false → chunks whose ExpiresAt is in the past are excluded
	MinConfidence  *float64 // inclusive lower bound
	MinImportance  *float64 // inclusive lower bound
}

// SortField enumerates the orderings supported by the list op.
type SortField string

const (
	SortByCreatedAt  SortField = "created_at"
	SortByImportance SortField = "importance"
	SortByConfidence SortField = "confidence"
)

// ListRequest drives List: filter + sort + limit, with NO vector search. This is
// the "list without searching, only after filtering" primitive.
type ListRequest struct {
	Filter Filter
	SortBy SortField
	Desc   bool
	Limit  int
	Offset int
}

// MetadataStore is the READ contract for filtering, listing, and lexical
// (FTS5/BM25) search that the Retriever depends on. Default impl:
// modernc.org/sqlite (pure Go, no cgo). Entities/Topics live in child tables for
// ANY-membership filtering; chunk text is indexed by an FTS5 virtual table.
//
// Writes (memo-scoped ingest/delete) are NOT on this interface: they are
// cross-table atomic operations (chunks + entities + topics + FTS + vectors in
// one tx) owned by the concrete store, since splitting them across interfaces
// would force multiple transactions and a partial-write window.
type MetadataStore interface {
	// Candidates resolves a filter to the matching chunk-ID set — the survivor
	// set fed to VectorStore.SearchFiltered. Order is unspecified.
	Candidates(ctx context.Context, f Filter) ([]string, error)

	// CandidatesMatching is Candidates narrowed to chunks whose text contains
	// the literal substring (case-insensitive, SQL-wildcard-escaped) — the
	// chain mode's exact-narrowing stage. The pattern is ONE literal
	// substring: no tokenization, no AND-of-terms, no globbing.
	CandidatesMatching(ctx context.Context, f Filter, literal string) ([]string, error)

	// List returns full chunks by filter + sort + limit, with NO scoring.
	List(ctx context.Context, req ListRequest) ([]Chunk, error)

	// Lexical runs FTS5 BM25 over the filtered set and returns ranked results
	// with LexicalScore populated (higher = more relevant).
	Lexical(ctx context.Context, query string, f Filter, topK int) ([]ScoredChunk, error)

	// ChunksByMemoIDs returns each memo's chunks ordered by seq — the batched
	// sibling fetch behind parent-section expansion.
	ChunksByMemoIDs(ctx context.Context, memoIDs []string) (map[string][]Chunk, error)
}

// VectorStore is the read contract for vector scoring. The default keeps vectors
// as BLOB columns in the same SQLite database and computes cosine in Go over the
// candidates: exact, without an approximate index. The cost grows with the
// number of chunks that pass the filter; a store with an index of its own can
// be put behind this interface.
type VectorStore interface {
	// SearchFiltered scores query ONLY against candidateIDs and returns the top-K
	// by cosine (VectorScore populated). candidateIDs == nil falls back to the
	// default candidate set (active, non-expired), not literally every row.
	// This filter-first contract is the core retrieval primitive.
	SearchFiltered(ctx context.Context, query []float32, candidateIDs []string, topK int) ([]ScoredChunk, error)

	// VectorsByChunkID returns the stored vectors for the given chunk IDs —
	// MMR's candidate-vs-candidate similarity input. Chunks without a
	// vector (pending embedding) are simply absent from the map.
	VectorsByChunkID(ctx context.Context, chunkIDs []string) (map[string][]float32, error)
}
