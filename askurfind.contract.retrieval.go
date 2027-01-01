// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import "context"

// RetrieveMode selects how a query is answered. The usual modes are semantic
// and hybrid. Hybrid lets the semantic score lead: the lexical score ranks chunks
// without a vector, breaks ties toward literal matches, and carries the ranking
// alone when the embedder is down. Chain narrows by a literal match first and
// cannot find anything that first stage misses, so it has to be asked for.
type RetrieveMode string

const (
	// RetrieveModeSemantic: filter → cosine over the surviving chunks.
	RetrieveModeSemantic RetrieveMode = "semantic"
	// RetrieveModeLexical: filter → FTS5 BM25 over the surviving chunks.
	RetrieveModeLexical RetrieveMode = "lexical"
	// RetrieveModeHybrid: run lexical + semantic independently over the
	// filtered set, fuse semantic-primary (see fuseScores) — never worse than
	// semantic, resilient to embedder outage.
	RetrieveModeHybrid RetrieveMode = "hybrid"
	// RetrieveModeList: filter + sort + limit, NO scoring.
	RetrieveModeList RetrieveMode = "list"
	// RetrieveModeChain: exact-match narrowing (OS grep / FTS) FIRST, then
	// semantic over ONLY the narrowed set. Precision-first; recall-lossy by
	// design — use for "rank the memos that literally mention X".
	RetrieveModeChain RetrieveMode = "chain"
)

// RetrieveRequest is the unified query contract. Filter is applied first in every
// mode. Query is ignored for RetrieveModeList.
type RetrieveRequest struct {
	Query  string
	Filter Filter
	Mode   RetrieveMode
	// TopK caps results. A value <= 0 means "unlimited" (return all ranked
	// survivors) — the CLI always supplies a positive default.
	TopK int

	// Rerank applies a recency half-life decay plus Confidence/Importance boosts
	// to the (normalized) score, so a stale low-confidence chunk does not outrank
	// a fresh high-confidence one at equal similarity. Weights come from
	// RetrievalConfig; the applied multiplier is exposed as RerankFactor.
	Rerank bool

	// Diversify applies greedy MMR (RetrievalConfig.MMRLambda) over a widened
	// candidate list before the TopK cut — near-duplicate hits collapse and the
	// result set covers more distinct ground. Chunks pending embedding are
	// diversity-neutral (ranked by relevance alone, never flooded in).
	Diversify bool

	// Expand merges each hit's contiguous same-section sibling chunks into
	// ScoredChunk.ExpandedText (capped by RetrievalConfig.MaxExpandChars).
	// Chunk.Text is never modified; overlapping hits share one expansion.
	Expand bool

	// ExactPattern is the literal pattern for RetrieveModeChain's narrowing
	// stage: ONE literal substring, matched case-insensitively — no
	// tokenization, no AND-of-terms, no globbing. Chain requires it (and Query).
	ExactPattern string
}

// Retriever composes MetadataStore and VectorStore into the query modes above.
type Retriever interface {
	Retrieve(ctx context.Context, req RetrieveRequest) ([]ScoredChunk, error)
}
