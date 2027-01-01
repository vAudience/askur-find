// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// Config is the `.askur-find.config` (YAML) at the root of a memory folder: one
// config, one collection, one folder. configs/askurfind.config.example.yaml is
// the annotated reference.
//
// Durations are strings in the form time.ParseDuration reads. Secrets are
// named as ${VAR} references and never written into the file.
type Config struct {
	Version    int              `yaml:"version"    validate:"required,eq=1"`
	Collection CollectionConfig `yaml:"collection" validate:"required"`
	Embedding  EmbeddingConfig  `yaml:"embedding"  validate:"required"`
	Chunking   ChunkingConfig   `yaml:"chunking"   validate:"required"`
	Retrieval  RetrievalConfig  `yaml:"retrieval"  validate:"required"`
	Probe      ProbeConfig      `yaml:"similarity_probe"`
	Events     EventsConfig     `yaml:"events"`
	Validation ValidationConfig `yaml:"validation" validate:"required"`
}

type CollectionConfig struct {
	Name      string `yaml:"name"       validate:"required"`
	ShortCode string `yaml:"short_code" validate:"required,lowercase,max=8"` // a short label; the engine itself does not use it
}

// EmbeddingConfig pins the embedder. Model and Dimensions are fixed for a
// collection: changing either requires a new embedding of everything, and a
// silent mismatch of dimensions corrupts recall.
//
// Provider:
//   - "none": no embedder, a lexical-only collection (BM25 over memos and
//     events). Model and Dimensions may be omitted; default_mode must be
//     lexical, hybrid (which then ranks by words) or list.
//   - "external": the host program supplies the EmbeddingProvider through
//     OpenWithEmbedder; Model and Dimensions still pin the vectors it
//     produces. Open refuses it.
//   - local, openai, google, vllm: the built-in HTTP client for
//     OpenAI-compatible servers.
type EmbeddingConfig struct {
	Provider   string `yaml:"provider"   validate:"required,oneof=local openai google vllm external none"`
	Model      string `yaml:"model"      validate:"required_unless=Provider none"`
	Dimensions int    `yaml:"dimensions" validate:"required_unless=Provider none,gte=0"`
	// BaseURL is written out: no variable is filled in here.
	BaseURL string `yaml:"base_url" validate:"omitempty,url"`
	// APIKey is filled in by the config loader from a reference such as
	// "${ASKUR_FIND_EMBED_KEY:!required}". Only the reference belongs in the
	// file, never the secret itself.
	APIKey string `yaml:"api_key" validate:"omitempty"`
	// Vectors are ALWAYS L2-normalized (so retrieval similarity == dot product);
	// there is no toggle — an un-normalized store would silently corrupt ranking.
}

// ChunkingConfig controls the markdown-heading-based semantic chunker.
type ChunkingConfig struct {
	Strategy      string `yaml:"strategy"        validate:"required,oneof=markdown_heading"`
	HeadingLevels int    `yaml:"heading_levels"  validate:"gte=1,lte=6"` // split at H1..HN
	MaxChunkChars int    `yaml:"max_chunk_chars" validate:"gt=0"`
	MinChunkChars int    `yaml:"min_chunk_chars" validate:"gte=0"`
	OverlapChars  int    `yaml:"overlap_chars"   validate:"gte=0"`
}

// RetrievalConfig sets defaults for the query modes. RecencyHalfLife and the
// confidence, importance and recency weights drive the optional rerank; the
// semantic and lexical weights drive the fusion of hybrid mode. Everything but
// DefaultMode and TopK is optional; the defaults are in askurfind.retrieve.params.go.
type RetrievalConfig struct {
	DefaultMode      string  `yaml:"default_mode" validate:"required,oneof=semantic lexical hybrid list chain"`
	TopK             int     `yaml:"top_k"        validate:"gt=0"`
	RecencyHalfLife  string  `yaml:"recency_half_life" validate:"omitempty"` // e.g. "720h"
	ConfidenceWeight float64 `yaml:"confidence_weight" validate:"gte=0"`
	ImportanceWeight float64 `yaml:"importance_weight" validate:"gte=0"`
	// RecencyWeight joins confidence/importance in the rerank boost. The
	// decay curve itself comes from RecencyHalfLife; this weight scales how much
	// the decayed recency moves the final score. 0 (unset) = defaulted.
	RecencyWeight float64 `yaml:"recency_weight" validate:"gte=0"`
	// SemanticWeight scales the semantic score in hybrid mode. LexicalWeight is
	// what a chunk without a vector can reach (pending embeds, embedder down):
	// a lexical score never outranks a semantic one.
	// 0 (unset) = defaults (0.7 and 0.3).
	SemanticWeight float64 `yaml:"semantic_weight" validate:"gte=0"`
	LexicalWeight  float64 `yaml:"lexical_weight"  validate:"gte=0"`
	// MMRLambda balances relevance vs diversity for Diversify requests:
	// mmr = λ·relevance − (1−λ)·max-similarity-to-selected. 0 (unset) = 0.7.
	MMRLambda float64 `yaml:"mmr_lambda" validate:"gte=0,lte=1"`
	// MaxExpandChars caps parent-section expansion output per hit. 0 = 2000
	// (≈ one max-size chunk of surrounding context).
	MaxExpandChars int `yaml:"max_expand_chars" validate:"gte=0"`
}

// ProbeConfig configures the similarity probe at ingest: the chunks of each new
// active memo are compared with the collection, and very similar pairs are
// flagged on the IngestReport. It only reports. Similar can mean duplicate or
// contradiction; an embedding cannot tell which, so that is left to the
// caller. Only IngestFile probes, a bulk sync does not. The section is optional
// and off by default.
type ProbeConfig struct {
	Enabled bool `yaml:"enabled"`
	// Threshold is the flagging cosine floor. 0 (unset) = 0.90.
	Threshold float64 `yaml:"threshold" validate:"gte=0,lte=1"`
	// TopK is the number of top-scored chunk HITS considered per new chunk
	// (hits then dedup per other-memo, so the flag count can be lower and
	// the TopK+1-th most-similar memo is never seen). 0 (unset) = 2.
	TopK int `yaml:"top_k" validate:"gte=0,lte=10"`
}

// EventsConfig enables JSONL event logs (docs/jsonl-ingest.md). The section is
// optional and off by default, so that a stray *.jsonl in a memo folder is not
// indexed by accident.
type EventsConfig struct {
	// Enabled makes Ingest/Reconcile also index *.jsonl files (one event per
	// line) and unlocks IngestEventFile / DeleteEventSegments.
	Enabled bool `yaml:"enabled"`
	// Schema is the number every line must carry in its `schema` field: for logs
	// whose writer counts versions of its own. 0 (unset) = EventSchemaVersion.
	Schema int `yaml:"schema" validate:"gte=0"`
	// MaxLineBytes caps one line (excluding its newline); a longer line is
	// consumed, reported and NOT indexed. 0 (unset) = 1 MiB.
	MaxLineBytes int `yaml:"max_line_bytes" validate:"gte=0"`
	// Strict stops a file's ingest at its first malformed line (everything
	// before it is committed; the bad line blocks the file until fixed or the
	// segment is rebuilt) and fails the run. Default false: bad lines are
	// recorded and skipped, never silently.
	Strict bool `yaml:"strict"`
}

// ValidationConfig says how malformed `.memo.md` files are handled at ingest.
// Nothing is silently dropped: the weakest setting is a warning.
type ValidationConfig struct {
	OnUnknownField string `yaml:"on_unknown_field" validate:"required,oneof=warn error ignore"`
	OnMalformed    string `yaml:"on_malformed"     validate:"required,oneof=error warn"`
}
