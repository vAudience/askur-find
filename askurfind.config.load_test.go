// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const validConfigTmpl = `version: 1
collection:
  name: "test"
  short_code: "tst"
embedding:
  provider: "local"
  model: "test-model"
  dimensions: 1024
  base_url: "http://127.0.0.1:8000/v1"
  api_key: "${ASKUR_FIND_TEST_KEY:!required}"
chunking:
  strategy: "markdown_heading"
  heading_levels: 3
  max_chunk_chars: 2000
  min_chunk_chars: 200
  overlap_chars: 0
retrieval:
  default_mode: "hybrid"
  top_k: 10
  confidence_weight: 0.3
  importance_weight: 0.3
validation:
  on_unknown_field: "warn"
  on_malformed: "error"
`

func writeConfig(t *testing.T, dir, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ConfigFilename), []byte(content), 0o644))
}

func TestLoadConfig_ResolvesEnvInterpolation(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, validConfigTmpl)
	t.Setenv("ASKUR_FIND_TEST_KEY", "secret-value-123")

	cfg, err := LoadConfig(dir)
	require.NoError(t, err)
	assert.Equal(t, "secret-value-123", cfg.Embedding.APIKey, "${VAR} resolved from env")
	assert.Equal(t, 1024, cfg.Embedding.Dimensions)
}

func TestLoadConfig_MissingRequiredSecretFails(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, validConfigTmpl)
	_ = os.Unsetenv("ASKUR_FIND_TEST_KEY")
	_, err := LoadConfig(dir)
	assert.Error(t, err, "!required var missing from env must fail load")
}

func TestValidateConfig_CrossFieldChunkInvariants(t *testing.T) {
	base := Config{
		Version:    1,
		Collection: CollectionConfig{Name: "n", ShortCode: "sc"},
		Embedding:  EmbeddingConfig{Provider: "vllm", Model: "m", Dimensions: 8},
		Chunking:   ChunkingConfig{Strategy: "markdown_heading", HeadingLevels: 3, MaxChunkChars: 100, MinChunkChars: 10, OverlapChars: 10},
		Retrieval:  RetrievalConfig{DefaultMode: "hybrid", TopK: 10},
		Validation: ValidationConfig{OnUnknownField: "warn", OnMalformed: "error"},
	}
	require.NoError(t, validateConfig(&base), "baseline valid")

	bad := base
	bad.Chunking.MinChunkChars = 100 // == max
	assert.Error(t, validateConfig(&bad), "min must be < max")

	bad2 := base
	bad2.Chunking.OverlapChars = 50 // 50*2 == max → rejected
	assert.Error(t, validateConfig(&bad2), "overlap must be < max/2")

	okOverlap := base
	okOverlap.Chunking.OverlapChars = 40 // 40*2 < 100 → fine
	assert.NoError(t, validateConfig(&okOverlap))

	badMode := base
	badMode.Retrieval.DefaultMode = "teleport" // unknown mode stays invalid
	assert.Error(t, validateConfig(&badMode), "unknown default_mode must fail")

	chainMode := base
	chainMode.Retrieval.DefaultMode = "chain" // runnable → valid default
	assert.NoError(t, validateConfig(&chainMode), "chain is a valid default_mode")
}
