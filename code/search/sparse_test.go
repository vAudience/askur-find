// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Files a sparse checkout leaves out are not changes; the answer says that they
// were not searched.
func TestSparseCheckoutDoesNotDiffer(t *testing.T) {
	dir := fixture(t)
	require.NoError(t, os.Remove(filepath.Join(dir, ".env"))) // tracked, and then left out
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-qm", "y")
	gitRun(t, dir, "sparse-checkout", "set", "lib")
	require.NoFileExists(t, filepath.Join(dir, "web", "a.ts"))

	text := find(t, open(t, dir), FindRequest{Query: "parseHTTPHeader"}).Render()
	assert.Contains(t, text, "files as committed")
	assert.Contains(t, text, "not searched, 2 files not checked out (sparse checkout)")

	// A real deletion still is one.
	require.NoError(t, os.Remove(filepath.Join(dir, "lib", "lib.go")))
	assert.Contains(t, find(t, open(t, dir), FindRequest{Query: "parseHTTPHeader"}).Render(), "1 files differ")

	assert.NotContains(t, find(t, open(t, fixture(t)), FindRequest{Query: "parseHTTPHeader"}).Render(), "sparse")
}
