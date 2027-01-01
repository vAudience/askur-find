// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// Chunk is the ingested unit. A `.memo.md` is split into chunks by markdown
// heading structure (see ChunkingConfig); every downstream op — filter, list,
// lexical, semantic — operates on chunks, NOT raw files. The parent memo's
// front-matter is denormalized onto each chunk so the metadata store can filter
// without a join back to the file.
type Chunk struct {
	ID          string          `json:"id"`           // chk_… (prefixed nanoID)
	MemoID      string          `json:"memo_id"`      // parent mem_…
	Seq         int             `json:"seq"`          // order within the memo
	HeadingPath []string        `json:"heading_path"` // e.g. ["Deployment","Rollback"] — provenance for citation + parent-section expansion
	Text        string          `json:"text"`
	ContentHash string          `json:"content_hash"` // per-chunk hash → re-embed ONLY changed chunks on amend
	Frontmatter MemoFrontmatter `json:"frontmatter"`  // denormalized parent metadata (filter fields, incl. Outcome)
	// Subpath is the memo file's directory relative to the folder ("" = the
	// root, slash-separated), derived at ingest. Sub-directories serve as
	// categories.
	Subpath string `json:"subpath"`
	// EmbedPending reports that the chunk has NO vector yet (the embedder was
	// down at ingest): it is lexically retrievable but invisible to semantic
	// search until BackfillEmbeddings heals it — surfaced so consumers can
	// render the degradation.
	EmbedPending bool `json:"embed_pending"`
	// DocKind is the document kind the chunk belongs to (memo or event).
	// For an event, MemoID is the event id and Frontmatter is synthesized
	// (status active, created_at = ts, confidence/importance 0.5 so rerank
	// boosts are neutral and only recency moves it).
	DocKind DocKind `json:"doc_kind"`
	// Event is the event's provenance (nil for memos) — present on EVERY
	// chunk of an event, so every retrieval hit carries it.
	Event *EventMeta `json:"event,omitempty"`
}

// ScoredChunk is a chunk with its retrieval scores. VectorScore and
// LexicalScore are the raw signals of each retriever; Score is the final value
// results are ranked by. The parts stay visible so that a ranking can be
// explained.
type ScoredChunk struct {
	Chunk        Chunk   `json:"chunk"`
	Score        float64 `json:"score"`         // final rank key (fused, optionally reranked)
	VectorScore  float64 `json:"vector_score"`  // cosine similarity (0 if not scored semantically)
	LexicalScore float64 `json:"lexical_score"` // FTS5 BM25 (0 if not scored lexically)
	// RerankFactor is the multiplicative metadata boost applied when the request
	// set Rerank (0 = rerank did not run) — kept visible so a surprising
	// ordering is auditable down to the exact multiplier.
	RerankFactor float64 `json:"rerank_factor,omitempty"`
	// ExpandedText is the hit's surrounding markdown section (contiguous
	// same-section sibling chunks merged) when the request set Expand. Empty
	// when expansion did not run, added nothing beyond Text, or a higher-ranked
	// hit in the same section already carries it.
	ExpandedText string `json:"expanded_text,omitempty"`
}

// VectorRecord is the (chunk-id, embedding) pair persisted by the VectorStore.
// The embedding dimension MUST match EmbeddingConfig.Dimensions — a silent
// dimension mismatch is a corruption class, so the store rejects records whose
// length differs from the pinned dimension.
type VectorRecord struct {
	ChunkID string    `json:"chunk_id"`
	Vector  []float32 `json:"vector"`
}
