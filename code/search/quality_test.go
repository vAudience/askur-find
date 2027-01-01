// SPDX-License-Identifier: AGPL-3.0-only

package search

// Does a question find its place? An invented repository and invented notes
// (testdata/quality), a set of questions, and
// the place each should find. Small on purpose: it catches a ranking that got
// worse, it does not say how good the search is on a real tree.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/code/index"
)

const (
	qualityDir   = "../../testdata/quality"
	qualityTop   = 3  // every expected place is among the first three entries
	qualityFirst = 19 // and at least so many are the first one
)

func TestQuestionsFindTheirPlaces(t *testing.T) {
	t.Setenv(index.EnvCacheDir, t.TempDir())
	// A copy without git: the repository around the test data is not searched.
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS(qualityDir)))
	require.NoError(t, os.Remove(filepath.Join(dir, "questions.tsv")))
	raw, err := os.ReadFile(filepath.Join(qualityDir, "questions.tsv"))
	require.NoError(t, err)
	e := open(t, dir)

	first, asked := 0, 0
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		f := strings.Split(line, "\t")
		require.GreaterOrEqual(t, len(f), 3, line) // a fourth column: why it is missed
		question, path, piece := f[0], f[1], f[2]
		a, err := e.Find(context.Background(), FindRequest{Query: question})
		require.NoError(t, err)
		asked++
		rank := 0
		for i, en := range a.Entries {
			if en.Path == path && strings.Contains(en.Text+"\n"+strings.Join(en.Body, "\n"), piece) {
				rank = i + 1
				break
			}
		}
		if rank == 1 {
			first++
		}
		t.Logf("rank %d  %s", rank, question)
		if len(f) > 3 {
			// Kept in the set so that it is seen; take the mark off once found.
			assert.True(t, rank == 0 || rank > qualityTop, "%q is found now (rank %d)", question, rank)
			continue
		}
		assert.True(t, rank >= 1 && rank <= qualityTop, "%q: %s %q at rank %d", question, path, piece, rank)
	}
	t.Logf("%d of %d first", first, asked)
	assert.GreaterOrEqual(t, first, qualityFirst)
}
