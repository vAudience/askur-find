// SPDX-License-Identifier: AGPL-3.0-only

package repo

import (
	"context"
	"strings"

	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What git says in an error carries nothing that steers a terminal.
func TestGitErrorsAreCleaned(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	_, err := git(context.Background(), dir, "rev-parse", "--verify", "\x1b[2J\u202ex")
	require.Error(t, err)
	_, err = git(context.Background(), dir, "cat-file", "-t", "\x1b[2J\u202ex")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "\x1b")
	assert.NotContains(t, err.Error(), "\u202e")
}

// Ignore rules built to be slow end the call; they are not quietly dropped.
func TestCostlyIgnoreRulesEndTheCall(t *testing.T) {
	g := newIgnorer()
	g.add("", []byte(strings.Repeat("*"+strings.Repeat("a?", 60)+"*z\n", 200)))
	g.most = 50 * time.Millisecond
	name := strings.Repeat("a", 200)
	start := time.Now()
	var err error
	for i := 0; i < 10_000 && err == nil; i++ {
		_, err = g.ignored(func() bool { return g.matchPath(name) })
	}
	assert.ErrorIs(t, err, errIgnoreCostly)
	// Without an end it takes many minutes; a busy machine is slow too.
	assert.Less(t, time.Since(start), time.Minute)
}
