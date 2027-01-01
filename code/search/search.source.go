// SPDX-License-Identifier: AGPL-3.0-only

package search

// Lines of files, shown within the budget. What does not fit is remembered as
// line numbers, not as text: the index holds no copy of a file.

import (
	"context"
	"fmt"
	"strings"
)

// stretch is lines From..To of one file as it was.
type stretch struct {
	Path, Hash string
	From, To   int
}

func (e *Engine) stretchOf(p string, from, to int) stretch {
	return stretch{Path: p, Hash: e.files[p].Hash, From: from, To: to}
}

// load reads a file once per engine.
func (e *Engine) load(p string) ([]string, bool) {
	if l, ok := e.loaded[p]; ok {
		return l, true
	}
	l, ok := e.lines(p)
	if ok {
		e.loaded[p] = l
	}
	return l, ok
}

// fitSource fills the answer with numbered lines up to the budget and keeps the
// rest for --more.
func (e *Engine) fitSource(ctx context.Context, a *Answer, all []stretch, budget int) (*Answer, error) {
	used := 0
	var rest []stretch
	for i, s := range all {
		lines, ok := e.load(s.Path)
		if !ok || e.files[s.Path].Hash != s.Hash {
			a.Notes = append(a.Notes, shown(s.Path)+" changed since; its lines are not shown")
			continue
		}
		from, to := max(1, s.From), min(len(lines), s.To)
		head := shown(s.Path) + ":" + span(from, to) + " of " + itoa(len(lines))
		if e.differs[s.Path] {
			head += " (differs from commit)"
		}
		n := from
		for ; n <= to; n++ {
			en := Entry{Section: head, Path: s.Path, Start: n, Text: clean(lines[n-1]), Hash: s.Hash}
			t := tokens(a.line(&en)) + 2
			if len(a.Entries) > 0 && used+t > budget {
				break
			}
			used += t
			a.Entries = append(a.Entries, en)
		}
		if n <= to {
			s.From = n
			rest = append([]stretch{s}, all[i+1:]...)
			break
		}
	}
	if len(rest) > 0 {
		var key strings.Builder
		for _, s := range rest {
			lines, ok := e.load(s.Path)
			if !ok {
				continue
			}
			for n := max(1, s.From); n <= min(len(lines), s.To); n++ {
				a.Omitted++
				a.OmitTok += tokens(clean(lines[n-1])) + 2
			}
			fmt.Fprintf(&key, "%s|%s|%d-%d\n", s.Path, s.Hash, s.From, s.To)
		}
		a.More = e.pageID(a.cmd, key.String())
		if err := e.ix.SavePage(ctx, a.More, page{Source: true, Cmd: a.cmd, Stretches: rest}); err != nil {
			return nil, err
		}
	}
	a.Next = a.next()
	return a, nil
}

// pageID names a kept rest; it differs between work trees and commands.
func (e *Engine) pageID(cmd, key string) string {
	return morePrefix + digest(e.repo.Root + "\x00" + cmd + "\x00" + key)[:handleLen+3]
}
