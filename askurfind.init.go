// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// What InitFolder needs: the starter config, and the default limit of a list. It is in the library, so that the command line and
// other programs behave alike.

// DefaultListLimit caps the results of List when the request leaves Limit
// unset.
const DefaultListLimit = 50

// defaultConfigTemplate is written by InitFolder. Secrets are ${VAR} refs.
const defaultConfigTemplate = `version: 1

collection:
  name: "askur-find-memory"
  short_code: "mem"

embedding:
  provider: "local"
  model: "your-embedding-model"
  dimensions: 1024
  base_url: "http://127.0.0.1:8000/v1"
  api_key: "${ASKUR_FIND_EMBED_KEY:!required}"

chunking:
  strategy: "markdown_heading"
  heading_levels: 3
  max_chunk_chars: 2000
  min_chunk_chars: 200
  overlap_chars: 0

retrieval:
  default_mode: "semantic"
  top_k: 10
  # 90d half-life: memo corpora hold durable knowledge — recency is a gentle
  # rerank tie-breaker, not a dominant decay.
  recency_half_life: "2160h"
  confidence_weight: 0.3
  importance_weight: 0.2
  recency_weight: 0.15
  # Semantic-primary hybrid fusion: scale of the semantic score + the fill-in
  # budget for embedder-invisible chunks (lexical never outranks semantic).
  semantic_weight: 0.7
  lexical_weight: 0.3
  mmr_lambda: 0.7
  max_expand_chars: 2000

events:
  # JSONL event-log ingest (docs/jsonl-ingest.md); off by default.
  enabled: false

validation:
  on_unknown_field: "warn"
  on_malformed: "error"
`
