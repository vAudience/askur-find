// SPDX-License-Identifier: AGPL-3.0-only

package parse

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// All parses of the process share one bound, by the size of their sources.
func TestParsesShareOneBound(t *testing.T) {
	g := newGate()
	big := 1 << 20
	first, ok := g.enter(big, time.Second)
	require.True(t, ok)
	second, ok := g.enter(big, time.Second)
	require.True(t, ok)
	_, ok = g.enter(1, 20*time.Millisecond)
	assert.False(t, ok, "a third parse beside two of the largest files")
	first()
	small, ok := g.enter(1, time.Second)
	require.True(t, ok)
	small()
	second()
	assert.Len(t, g.shares, gateShares, "nothing is lost")
}

// A parse that cannot start says so, and File goes through the gate.
func TestParsersAheadMakeAFileWait(t *testing.T) {
	for range gateShares {
		<-parsing.shares
	}
	given := make(chan struct{})
	go func() {
		defer close(given)
		time.Sleep(100 * time.Millisecond)
		for range gateShares {
			parsing.shares <- struct{}{}
		}
	}()
	start := time.Now()
	symbols, status := File("python", []byte("def f():\n    pass\n"))
	assert.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
	assert.Equal(t, StatusParsed, status)
	assert.Len(t, symbols, 1)
	<-given
}

// Listing a file costs what its size costs, however its names are arranged.
func TestManyNamesInOneDeclarationEnd(t *testing.T) {
	// What grows with the square of the size takes many minutes. The limit is far
	// from both, since the race detector and a busy machine are slow.
	const limit = time.Minute
	defer func(d time.Duration) { parseDeadline = d }(parseDeadline)
	parseDeadline = limit
	names := func(size int, sep, tail string) string {
		var b strings.Builder
		for i := 0; b.Len() < size; i++ {
			b.WriteString("n" + strconv.Itoa(i) + tail + sep)
		}
		return b.String() + "last" + tail
	}
	for name, c := range map[string]struct{ lang, src string }{
		"go":       {"go", "package p\n\n// " + strings.Repeat("d ", 100_000) + "\nvar " + names(700_000, ",", "") + " int\n"},
		"ts":       {"typescript", "const " + names(60_000, ",", "=1") + ";\n"},
		"comment":  {"typescript", strings.Repeat("//c\n", 30_000) + "const " + names(40_000, ",", "=1") + ";\n"},
		"markdown": {"markdown", "# " + strings.Repeat("h", 500_000) + "\n" + strings.Repeat("## s\nx\n", 6000)},
	} {
		start := time.Now()
		symbols, _ := File(c.lang, []byte(c.src))
		assert.Less(t, time.Since(start), limit, name)
		require.NotEmpty(t, symbols, name)
		assert.LessOrEqual(t, len(symbols), maxSymbols, name)
		size := 0
		for _, s := range symbols {
			size += len(s.Name) + len(s.Signature) + len(s.Doc)
		}
		assert.Less(t, size, maxSymbols*(maxName+maxSignature+maxDoc+20), name)
	}
}

// Waiting for the gate is bounded for each parse, also for those queued behind
// another that waits.
func TestWaitingForTheGateDoesNotAddUp(t *testing.T) {
	g := newGate()
	for range gateShares {
		<-g.shares
	}
	const patience = 300 * time.Millisecond
	done := make(chan struct{})
	start := time.Now()
	for range 4 {
		go func() {
			_, ok := g.enter(1, patience)
			assert.False(t, ok)
			done <- struct{}{}
		}()
	}
	for range 4 {
		<-done
	}
	assert.Less(t, time.Since(start), 3*patience, "one after the other they take 4")
}
