// SPDX-License-Identifier: AGPL-3.0-only

package search

// The lines shown with the best hits, so that one command is enough.

import (
	"strconv"
	"strings"

	"github.com/vAudience/askur-find/code/parse"
)

const (
	bodyHits   = 3  // hits that may carry lines
	wholeLines = 30 // a place up to this long is shown whole if it fits
	shownLines = 12 // of a longer one: its head and the matching lines
	headShown  = 3
	around     = 1
)

func clip(s string, n int) string { return parse.Clip(s, n) }

func numbered(lines []string, n int) string {
	return "   " + strconv.Itoa(n) + "\t" + clean(lines[n-1])
}

// addBodies gives the first definitions, sections or (for a sentence found
// literally) places their lines, within the budget.
func (e *Engine) addBodies(all []Entry, read func(string) []string, terms, words []string, budget int, inWords bool) {
	used, given := 0, 0
	for i := range all {
		en := &all[i]
		if given == bodyHits || used >= budget {
			return
		}
		h := en.handle
		// Mentions already show their line; only the places themselves get more.
		if h == nil || (en.Certainty == NotChecked && !inWords) {
			continue
		}
		lines := read(en.Path)
		if h.Start < 1 || h.End > len(lines) || h.Start > h.End {
			continue
		}
		room := (budget - used) * charsPerToken
		if given == 0 && bodyHits > 1 && h.End-h.Start+1 > wholeLines {
			room = room * 2 / 3
		}
		body, clipped := excerpt(lines, h.Start, h.End, terms, words, room)
		if len(body) == 0 {
			continue
		}
		en.Body, en.Clipped = body, clipped
		if clipped {
			en.Body = append(en.Body, "   … lines "+span(h.Start, h.End)+" in full: "+command("open", e.repoFlag)+"(handle above)")
		}
		for _, l := range en.Body {
			used += tokens(l)
		}
		given++
	}
}

// excerpt is the whole place if short, else its head and the lines that match.
func excerpt(lines []string, start, end int, terms, words []string, room int) ([]string, bool) {
	if end-start+1 <= wholeLines {
		var out []string
		size := 0
		for n := start; n <= end; n++ {
			out = append(out, numbered(lines, n))
			size += len(out[len(out)-1])
		}
		if size <= room {
			return out, false
		}
	}
	// Rank the lines: the asked text itself, then the number of words held.
	weight := map[int]int{}
	for n := start; n <= end; n++ {
		low := strings.ToLower(lines[n-1])
		w := 0
		for _, t := range terms {
			if strings.Contains(low, strings.ToLower(t)) {
				w += len(words) + 1
			}
		}
		for _, word := range words {
			if strings.Contains(low, stem(word)) {
				w++
			}
		}
		if w > 0 {
			weight[n] = w
		}
	}
	keep := map[int]bool{}
	for n := start; n <= min(end, start+headShown-1); n++ {
		keep[n] = true
	}
	for want := len(words)*2 + 2; want > 0 && len(keep) < shownLines; want-- {
		for n := start; n <= end && len(keep) < shownLines; n++ {
			if weight[n] == want {
				for k := max(start, n-around); k <= min(end, n+around); k++ {
					keep[k] = true
				}
			}
		}
	}
	for n := start; n <= end && len(keep) < shownLines; n++ {
		keep[n] = true
	}
	var out []string
	size, last := 0, start-1
	for n := start; n <= end; n++ {
		if !keep[n] {
			continue
		}
		l := numbered(lines, n)
		if size += len(l); size > room && len(out) > 0 {
			break
		}
		if n > last+1 {
			out = append(out, "   …")
		}
		out, last = append(out, l), n
	}
	return out, true
}
