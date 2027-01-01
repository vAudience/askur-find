// SPDX-License-Identifier: AGPL-3.0-only

package search

// Ranking over whole places — a definition with its doc comment and body, a
// section of a note, a stretch of any other file — so that a question in words
// finds the place even when no single line holds them.

import (
	"bytes"
	"context"
	"math"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/vAudience/askur-find/code/index"
	"github.com/vAudience/askur-find/code/repo"
)

const (
	windowLines   = 40 // a file without definitions is read in stretches
	minLooseLines = 2
	bm25K         = 1.2
	bm25B         = 0.75
	nameBoost     = 1.2
	headBoost     = 0.8 // word in the doc comment or signature
	testWeight    = 0.6
	logWeight     = 0.35
	noteWeight    = 0.6 // a note describes; the code is where it happens
	oldWeight     = 0.4 // archived text
	noteHits      = 3   // of the ranked places, so notes cannot crowd out code
	headLines     = 6
	minStem       = 4
	titleChars    = 100
	perFileLimit  = 3
	// Places holding a word that are kept for ranking: of one file and of all.
	// A tree of repeated text must not be held as a whole.
	maxHeldFile = 4000
	maxHeld     = 200_000
)

type block struct {
	path, name, recv, title string
	start, end              int
	code                    int // first line after the doc comment
	length                  float64
	tf                      []int
	inName, inHead          []bool
	score                   float64
	also                    []string // further names defined over the same lines
}

// stem cuts common English endings so that "renamed" meets "rename".
func stem(w string) string {
	for _, suf := range []string{"ing", "ies", "ed", "es", "s"} {
		if len(w)-len(suf) >= minStem && strings.HasSuffix(w, suf) {
			return strings.TrimSuffix(w, suf)
		}
	}
	return w
}

// queryWords are the distinct words of a query that carry meaning.
func queryWords(terms []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range terms {
		for _, w := range index.Words(t) {
			if !stopWords[w] && len(w) > 1 && !seen[w] {
				seen[w] = true
				out = append(out, w)
				if len(out) == maxWords {
					return out
				}
			}
		}
	}
	return out
}

func windows(lines []string) []block {
	var out []block
	for from := 0; from < len(lines); from += windowLines {
		title := ""
		for _, l := range lines[from:] {
			if title = strings.TrimSpace(l); title != "" {
				break
			}
		}
		out = append(out, block{title: title, start: from + 1, end: min(len(lines), from+windowLines)})
	}
	return out
}

// looseComments are comment blocks no definition holds: the head of a file, a
// note above a group. They often say where something is decided.
func looseComments(lines []string, defs []index.Def) []block {
	held := make([]bool, len(lines))
	for _, d := range defs {
		for n := max(1, d.DocStart); n <= min(d.End, len(lines)); n++ {
			held[n-1] = true
		}
	}
	var out []block
	start, title, inBlock := 0, "", false
	for i := 0; i <= len(lines); i++ {
		comment := false
		if i < len(lines) && !held[i] {
			l := strings.TrimSpace(lines[i])
			comment = inBlock || strings.HasPrefix(l, "//") || strings.HasPrefix(l, "/*") || strings.HasPrefix(l, "#")
			if strings.HasPrefix(l, "/*") {
				inBlock = true
			}
			if strings.Contains(l, "*/") {
				inBlock = false
			}
			if comment && title == "" {
				title = strings.TrimSpace(strings.TrimLeft(l, "/*# "))
			}
		}
		switch {
		case comment && start == 0:
			start = i + 1
		case !comment && start != 0:
			if i-start+1 >= minLooseLines {
				out = append(out, block{title: title, start: start, end: i})
			}
			start, title = 0, ""
		}
	}
	return out
}

// pathWeight ranks a file's places down by what kind of file it is.
func pathWeight(p, phrase string) float64 {
	w := 1.0
	switch {
	case strings.Contains(strings.ToLower(p), "changelog"):
		w = logWeight
	case testPathRe.MatchString(p) && !strings.Contains(phrase, "test"):
		w = testWeight
	case repo.Lang(p) == repo.LangMarkdown:
		w = noteWeight
	}
	if strings.Contains(p, "archive") {
		w *= oldWeight
	}
	return w
}

// uncovered are the stretches of code that no definition and no comment block
// holds, in windows.
func uncovered(lines []string, held []block) []block {
	taken := make([]bool, len(lines))
	for _, u := range held {
		for n := max(1, u.start); n <= min(u.end, len(lines)); n++ {
			taken[n-1] = true
		}
	}
	var out []block
	from := -1
	for i := 0; i <= len(lines); i++ {
		if i < len(lines) && !taken[i] && !importRe.MatchString(lines[i]) {
			if from < 0 {
				from = i
			}
			continue
		}
		if from < 0 {
			continue
		}
		for _, w := range windows(lines[from:i]) {
			if w.title != "" && w.end-w.start >= minLooseLines-1 {
				w.start, w.end = w.start+from, w.end+from
				out = append(out, w)
			}
		}
		from = -1
	}
	return out
}

// blocks returns the places holding the most telling of the words, and how many
// places held enough of them.
func (e *Engine) blocks(ctx context.Context, s *scope, words []string, query string) (best []block, held int, partly bool, err error) {
	all, cut, err := e.ix.All(ctx, s.path)
	if err != nil {
		return nil, 0, false, err
	}
	var kept atomic.Int64
	var dropped atomic.Bool
	// The listing is in path order: each file's definitions are a piece of it,
	// not a copy.
	defs := map[string][]index.Def{}
	for from, to := 0, 0; from < len(all); from = to {
		for to = from; to < len(all) && all[to].Path == all[from].Path; to++ {
		}
		defs[all[from].Path] = all[from:to:to]
	}
	stems := make([]string, len(words))
	for i, w := range words {
		stems[i] = stem(w)
	}
	paths := e.searched(s)
	found := make([][]block, len(paths))
	counts := make([]int, len(paths))
	lengths := make([]float64, len(paths))
	err = e.each(ctx, paths, func() func(int, []byte) {
		var low []byte
		var starts []int // where each line begins, and one past the last
		return func(i int, src []byte) {
			p := paths[i]
			src = bytes.TrimSuffix(src, []byte("\n"))
			low = lower(low, src)
			// One string per file; every place below is a slice of it.
			text := string(low)
			starts = append(starts[:0], 0)
			for at := 0; ; {
				n := strings.IndexByte(text[at:], '\n')
				if n < 0 {
					break
				}
				at += n + 1
				starts = append(starts, at)
			}
			count := len(starts)
			starts = append(starts, len(text)+1)
			between := func(from, to int) string { return text[starts[from-1] : starts[to]-1] }
			orig := func() []string { return strings.Split(string(src), "\n") }

			var units []block
			switch {
			case len(defs[p]) > 0:
				// Many names may span the same lines (one long declaration):
				// that is one place, looked at once and found by any of them.
				at := map[[2]int]int{}
				for _, d := range defs[p] {
					if !s.kind(d.Kind) || d.End > count {
						continue
					}
					if j, ok := at[[2]int{d.DocStart, d.End}]; ok {
						units[j].also = append(units[j].also, d.Recv, d.Name)
						continue
					}
					at[[2]int{d.DocStart, d.End}] = len(units)
					title := d.Signature
					if d.Doc != "" {
						title += " — " + d.Doc
					}
					units = append(units, block{name: d.Name, recv: d.Recv, title: title, start: d.DocStart, code: d.Start, end: d.End})
				}
				if len(s.req.Kinds) > 0 {
					break
				}
				lang, all := repo.Lang(p), orig()
				if lang != repo.LangMarkdown {
					units = append(units, looseComments(all, defs[p])...)
				}
				// Go has nothing outside declarations; scripts, routes and
				// test suites do, and so does a note past the section limit.
				if lang != repo.LangGo {
					units = append(units, uncovered(all, units)...)
				}
			case len(s.req.Kinds) > 0:
			default:
				units = windows(orig())
			}
			for _, u := range units {
				u.path = p
				u.end = min(u.end, count)
				if u.start < 1 || u.start > u.end {
					continue
				}
				body := between(u.start, u.end)
				u.length = float64(len(body)/charsPerToken + 1)
				counts[i]++
				lengths[i] += u.length
				u.tf = make([]int, len(stems))
				matched := false
				for j, st := range stems {
					u.tf[j] = strings.Count(body, st)
					matched = matched || u.tf[j] > 0
				}
				if !matched {
					continue
				}
				if len(found[i]) == maxHeldFile || kept.Add(1) > maxHeld {
					dropped.Store(true)
					break
				}
				u.inName, u.inHead = make([]bool, len(stems)), make([]bool, len(stems))
				name := u.name
				if name == "" {
					name = u.title
				}
				named := strings.ToLower(strings.Join(index.Words(u.recv+" "+name+" "+strings.Join(u.also, " ")), " "))
				// The doc comment in full, and the first lines after it.
				head := between(u.start, max(u.start, min(u.end, max(u.code, u.start)-1+headLines)))
				for j, st := range stems {
					u.inName[j] = strings.Contains(named, st)
					u.inHead[j] = strings.Contains(head, st)
				}
				// A title may be a piece of the file: copied, or the whole
				// file stays in memory for one line.
				u.title = strings.Clone(clip(u.title, titleChars))
				found[i] = append(found[i], u)
			}
		}
	})
	if err != nil {
		return nil, 0, false, err
	}

	total, sum := 0, 0.0
	df := make([]int, len(stems))
	var out []block
	for i := range found {
		total += counts[i]
		sum += lengths[i]
		for _, u := range found[i] {
			for j := range stems {
				if u.tf[j] > 0 {
					df[j]++
				}
			}
			out = append(out, u)
		}
	}
	if total == 0 {
		return nil, 0, false, nil
	}
	avg := sum / float64(total)
	phrase := strings.ToLower(query)
	weights := map[string]float64{}
	for i := range out {
		u := &out[i]
		distinct := 0
		for j := range stems {
			idf := math.Log(1 + (float64(total-df[j])+0.5)/(float64(df[j])+0.5))
			if tf := float64(u.tf[j]); tf > 0 {
				distinct++
				u.score += idf * tf * (bm25K + 1) / (tf + bm25K*(1-bm25B+bm25B*u.length/avg))
			}
			if u.inName[j] {
				u.score += nameBoost * idf
			}
			if u.inHead[j] {
				u.score += headBoost * idf
			}
		}
		// Covering more of the question counts beyond the single words.
		u.score *= float64(distinct) / float64(len(stems))
		if distinct < min(2, len(stems)) {
			u.score = 0
		}
		w, ok := weights[u.path]
		if !ok {
			w = pathWeight(u.path, phrase)
			weights[u.path] = w
		}
		u.score *= w
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].path < out[j].path
	})
	perFile := map[string]int{}
	notes := 0
	for _, u := range out {
		if u.score == 0 {
			break
		}
		held++
		if len(best) == blockHits {
			continue
		}
		note := repo.Lang(u.path) == repo.LangMarkdown && !s.onlyNotes()
		if perFile[u.path] < perFileLimit && (!note || notes < noteHits) {
			perFile[u.path]++
			if note {
				notes++
			}
			best = append(best, u)
		}
	}
	return best, held, cut || dropped.Load(), nil
}
