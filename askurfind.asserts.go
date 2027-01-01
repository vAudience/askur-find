// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// Compile-time checks that the types satisfy their interfaces.
var (
	_ MetadataStore     = (*Store)(nil)
	_ VectorStore       = (*Store)(nil)
	_ Retriever         = (*retriever)(nil)
	_ EmbeddingProvider = (*openAIEmbedder)(nil)
)
