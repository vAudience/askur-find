// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"github.com/vAudience/askur-find/askurfindtest"
	"testing"
)

// newFakeEmbedder is the shared fake under a short name.
func newFakeEmbedder(dim int) *askurfindtest.FakeEmbedder { return askurfindtest.NewFakeEmbedder(dim) }

// testEmbedCfg pins the embedding stamps used by ingester-level tests; the
// model/dimensions must match the pending predicate or every chunk would read
// as awaiting a re-embed.
func testEmbedCfg() EmbeddingConfig {
	return EmbeddingConfig{Provider: "vllm", Model: "m", Dimensions: testDim}
}

// writeMemo writes a memo file into dir and returns its path.
func writeMemo(t *testing.T, dir, name, content string) string {
	t.Helper()
	path, err := askurfindtest.WriteMemo(dir, name, content)
	if err != nil {
		t.Fatalf("write memo %s: %v", name, err)
	}
	return path
}
