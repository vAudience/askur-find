// SPDX-License-Identifier: AGPL-3.0-only

package parse

// Parsing is what costs memory: a tree of a file of one megabyte of short
// expressions is hundreds of megabytes while it lasts. The bound is for the
// whole process: every parse, of any language, takes its share of one gate by
// the size of its source, and gives it back when the parser has really ended,
// also one that nobody waits for any more.

import "time"

const (
	gateUnit     = 256 << 10 // source bytes one share stands for
	gateShares   = 8         // 2 MB of source in parsers at once
	gateLargest  = 4         // a file of the size limit: two at once
	gatePatience = 90 * time.Second
)

type gate struct {
	turn   chan struct{} // one taker at a time, so that two cannot each hold half
	shares chan struct{}
}

func newGate() *gate {
	g := &gate{turn: make(chan struct{}, 1), shares: make(chan struct{}, gateShares)}
	for range gateShares {
		g.shares <- struct{}{}
	}
	return g
}

var parsing = newGate()

func shares(size int) int { return min(gateLargest, max(1, (size+gateUnit-1)/gateUnit)) }

// enter takes the shares of a source of size bytes; false when the parsers
// ahead did not end in time.
func (g *gate) enter(size int, patience time.Duration) (leave func(), ok bool) {
	// The patience runs from here: waiting for the turn counts too.
	timer := time.NewTimer(patience)
	defer timer.Stop()
	select {
	case g.turn <- struct{}{}:
		defer func() { <-g.turn }()
	case <-timer.C:
		return nil, false
	}
	give := func(n int) {
		for range n {
			g.shares <- struct{}{}
		}
	}
	n := shares(size)
	for taken := range n {
		select {
		case <-g.shares:
		case <-timer.C:
			give(taken)
			return nil, false
		}
	}
	return func() { give(n) }, true
}
