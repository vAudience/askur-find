// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"path/filepath"
	"time"

	"github.com/vAudience/askur-find/internal/names"
)

// ConfigFilename is the config file at the root of a memory folder.
const ConfigFilename = names.ConfigFile

// ConfigPath is the config file of folder.
func ConfigPath(folder string) string { return filepath.Join(folder, ConfigFilename) }

// LoadConfig loads, resolves (${VAR} interpolation), and validates a Config
// from the given folder's .askur-find.config. Validation is struct-tag validation plus
// cross-field invariants the tags cannot express.
func LoadConfig(folder string) (*Config, error) {
	path := ConfigPath(folder)
	var cfg Config
	err := loadYAML(path, &cfg)
	if err == nil {
		err = validateConfig(&cfg)
	}
	if err != nil {
		return nil, newConfigInvalidError(err, path)
	}
	return &cfg, nil
}

func validateConfig(cfg *Config) error {
	if err := structValidator.Struct(cfg); err != nil {
		return newConfigInvalidError(err, "struct validation")
	}
	// Cross-field invariants (not expressible as single-field tags).
	if cfg.Chunking.MinChunkChars >= cfg.Chunking.MaxChunkChars {
		return newConfigInvalidError(nil, "chunking.min_chunk_chars must be < max_chunk_chars")
	}
	// Overlap is kept below half the chunk size. Near the full size each step
	// moves on by one rune only, and one large memo becomes a huge number of
	// almost equal chunks and embedding calls.
	if cfg.Chunking.OverlapChars*2 >= cfg.Chunking.MaxChunkChars {
		return newConfigInvalidError(nil, "chunking.overlap_chars must be < max_chunk_chars/2")
	}
	// Bound the RESOLVED rerank weight sum so the centered boost factor
	// 1 + Σ w·(x−0.5) stays positive for any x ∈ [0,1] even before the runtime
	// floor: worst case is Σw·0.5 subtracted, so Σw must stay < 2.
	p := resolveRetrievalParams(cfg.Retrieval)
	if p.confidenceWeight+p.importanceWeight+p.recencyWeight >= rerankWeightSumLimit {
		return newConfigInvalidError(nil, "retrieval rerank weights: confidence+importance+recency must sum below 2")
	}
	// A lexical-only collection cannot serve the embedding-dependent default
	// modes; refuse at load rather than failing every default query later.
	if cfg.Embedding.Provider == EmbedProviderNone &&
		(cfg.Retrieval.DefaultMode == string(RetrieveModeSemantic) || cfg.Retrieval.DefaultMode == string(RetrieveModeChain)) {
		return newConfigInvalidError(nil, "embedding.provider none requires retrieval.default_mode lexical, hybrid or list")
	}
	if cfg.Retrieval.RecencyHalfLife != "" {
		if _, err := time.ParseDuration(cfg.Retrieval.RecencyHalfLife); err != nil {
			return newConfigInvalidError(err, "retrieval.recency_half_life is not a valid duration")
		}
	}
	return nil
}
