// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/vAudience/askur-find/code/index"
	"github.com/vAudience/askur-find/code/parse"
	"github.com/vAudience/askur-find/code/repo"
)

// FindRequest is a query with its filters.
type FindRequest struct {
	Query  string
	More   []string // further queries asked in the same call
	Paths  []string // path prefixes or globs
	Langs  []string
	Kinds  []string // symbol kinds, or "text"
	Since  string   // commit-ish or date
	Budget int
}

const stringHeader = 16

const (
	kindText       = "text"
	rankedLimit    = 30
	likelyAside    = 4 // by-name hits listed beside an exact one
	blockHits      = 8 // ranked definitions and sections for a query in words
	maxLinesShown  = 8
	mentionChars   = 110
	docChars       = 90
	labelChars     = 40
	maxTextPerFile = 40
	maxTextHits    = 20_000   // kept lines of one search; beyond, one per file
	maxKeptLine    = 512      // bytes kept of a matching line
	maxReadCache   = 32 << 20 // bytes of lines kept while placing hits
	rankTest       = 3
	sectionExact   = "definitions (exact)"
	sectionLikely  = "by name, doc or signature (likely)"
	sectionBlocks  = "definitions and sections holding these words (likely)"
	sectionText    = "text matches (not checked), by enclosing definition"
)

var (
	identRe    = regexp.MustCompile(`^[A-Za-z_]\w*(\.[A-Za-z_]\w*)?$`)
	keywordRe  = regexp.MustCompile(`^(func|type|class|def|interface|const|var)\s+`)
	importRe   = regexp.MustCompile(`^\s*(import\b|from\s+\S+\s+import\b|\}\s*from\s+['"])`)
	stopWords  = map[string]bool{"the": true, "a": true, "an": true, "is": true, "are": true, "of": true, "to": true, "in": true, "for": true, "and": true, "or": true, "where": true, "what": true, "how": true, "does": true, "it": true, "on": true, "with": true, "which": true, "when": true}
	testPathRe = regexp.MustCompile(`(_test\.go$|\.(test|spec)\.[tj]sx?$|(^|/)(tests?|__tests__|testdata)/|(^|/)test_[^/]*\.py$)`)
)

type scope struct {
	req     FindRequest
	changed map[string]bool // nil = no --since
}

func (s *scope) path(p string) bool {
	if s.changed != nil && !s.changed[p] {
		return false
	}
	if len(s.req.Langs) > 0 && !has(s.req.Langs, repo.Lang(p)) {
		return false
	}
	if len(s.req.Paths) == 0 {
		return true
	}
	for _, want := range s.req.Paths {
		want = strings.TrimPrefix(strings.TrimSuffix(want, "/"), "./")
		if p == want || strings.HasPrefix(p, want+"/") {
			return true
		}
		if ok, _ := path.Match(want, p); ok {
			return true
		}
		if ok, _ := path.Match(want, path.Base(p)); ok {
			return true
		}
	}
	return false
}

// onlyNotes says whether the caller asked for notes alone.
func (s *scope) onlyNotes() bool { return len(s.req.Langs) == 1 && has(s.req.Langs, repo.LangMarkdown) }

func (s *scope) kind(k string) bool { return len(s.req.Kinds) == 0 || has(s.req.Kinds, k) }

func has(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) || (x == "ts" && v == repo.LangTypeScript) || (x == "py" && v == repo.LangPython) || (x == "md" && v == repo.LangMarkdown) {
			return true
		}
	}
	return false
}

// Find searches: definitions of exactly this name, then the places that hold
// these words, then text. The best hits come with their lines.
func (e *Engine) Find(ctx context.Context, req FindRequest) (*Answer, error) {
	for _, c := range []struct {
		what string
		most int
		args []string
	}{
		{"queries", MaxQueries, append([]string{req.Query}, req.More...)},
		{"paths", MaxRefs, req.Paths},
		{"languages", MaxRefs, req.Langs},
		{"kinds", MaxRefs, req.Kinds},
		{"--since values", 1, []string{req.Since}},
	} {
		if err := checkArgs(c.what, c.most, c.args); err != nil {
			return nil, err
		}
	}
	req.Budget = min(req.Budget, MaxBudget)
	a := e.answer()
	a.cmd = "find"
	e.nestedNotes(a)
	s := &scope{req: req}
	if req.Since != "" {
		changed, err := e.repo.ChangedSince(ctx, req.Since)
		if err != nil {
			return nil, err
		}
		for p := range e.differs {
			changed[p] = true
		}
		s.changed = changed
	}
	var queries []string
	for _, q := range append([]string{req.Query}, req.More...) {
		if q = strings.TrimSpace(q); q != "" {
			queries = append(queries, q)
		}
	}
	if len(queries) == 0 {
		a.Notes = append(a.Notes, "empty query")
		return a, nil
	}
	if len(queries) == 1 {
		all, err := e.findOne(ctx, a, s, queries[0], budgetOr(req.Budget, BudgetFind))
		if err != nil {
			return nil, err
		}
		return e.fit(ctx, a, all, budgetOr(req.Budget, BudgetFind))
	}
	// Several queries share the answer; what one does not use is not wasted on
	// another, each keeps its own rest.
	budget := budgetOr(req.Budget, min(budgetCeiling, BudgetFindEach*len(queries)))
	each := budget / len(queries)
	var shown []Entry
	for _, q := range queries {
		part := e.answer()
		part.cmd = "find"
		all, err := e.findOne(ctx, part, s, q, each)
		if err != nil {
			return nil, err
		}
		if part, err = e.fit(ctx, part, all, each); err != nil {
			return nil, err
		}
		if len(part.Entries) == 0 {
			shown = append(shown, Entry{Section: "== " + clean(q), Text: "no match"})
		}
		for _, en := range part.Entries {
			en.Section = "== " + clean(q) + ": " + en.Section
			shown = append(shown, en)
		}
		if part.More != "" {
			shown[len(shown)-1].Body = append(shown[len(shown)-1].Body,
				"   … "+itoa(part.Omitted)+" more for this query: "+command("find", e.repoFlag)+"--more "+part.More)
		}
		for _, n := range part.Notes {
			if !has(a.Notes, n) {
				a.Notes = append(a.Notes, n)
			}
		}
	}
	a.Entries = shown
	a.Next = a.next()
	return a, nil
}

// findOne collects and orders the hits of one query and gives the best their
// lines, within about two thirds of the budget.
func (e *Engine) findOne(ctx context.Context, a *Answer, s *scope, query string, budget int) ([]Entry, error) {
	if m := keywordRe.FindString(query); m != "" && identRe.MatchString(query[len(m):]) {
		query = query[len(m):]
	}
	// a|b|c asks for several names or literals at once.
	terms := []string{query}
	if !strings.ContainsAny(query, " \t") && strings.Contains(query, "|") {
		terms = nil
		for _, t := range strings.Split(query, "|") {
			if t != "" {
				terms = append(terms, t)
			}
		}
	}

	var exact, likely []Entry
	shown := map[string]bool{} // path:lines already listed
	files, held := map[string][]string{}, 0
	read := func(p string) []string {
		if l, ok := files[p]; ok {
			return l
		}
		l, _ := e.lines(p)
		if held > maxReadCache {
			clear(files)
			held = 0
		}
		files[p] = l
		held += int(e.files[p].Stat.Size) + len(l)*stringHeader
		return l
	}
	add := func(list *[]Entry, d index.Def, certainty, section string) {
		key := d.Path + ":" + itoa(d.DocStart) + "-" + itoa(d.End)
		if shown[key] || !s.path(d.Path) || !s.kind(d.Kind) {
			return
		}
		shown[key] = true
		text := d.Signature
		if d.Doc != "" {
			text += " — " + parse.Clip(d.Doc, docChars)
		}
		*list = append(*list, Entry{
			Section: section, Certainty: certainty, Path: d.Path, Start: d.Start, End: d.End,
			Text: clean(text), Differs: e.differs[d.Path], Hash: d.Hash,
			handle: e.place(d.Path, d.DocStart, d.End, d.Name, d.Recv, read(d.Path)),
		})
	}

	for _, term := range terms {
		if !identRe.MatchString(term) {
			continue
		}
		recv, name, dotted := strings.Cut(term, ".")
		if !dotted {
			recv, name = "", term
		}
		defs, err := e.ix.Named(ctx, name)
		if err != nil {
			return nil, err
		}
		if len(defs) == index.MaxNamed {
			a.Notes = append(a.Notes, "only the first "+itoa(index.MaxNamed)+" definitions named "+clean(name)+" were looked at")
		}
		// Same spelling first, production code before tests.
		sort.SliceStable(defs, func(i, j int) bool {
			if a, b := defs[i].Name == name, defs[j].Name == name; a != b {
				return a
			}
			return !testPathRe.MatchString(defs[i].Path) && testPathRe.MatchString(defs[j].Path)
		})
		for _, d := range defs {
			if recv == "" || strings.EqualFold(d.Recv, recv) {
				add(&exact, d, Exact, sectionExact)
			}
		}
	}
	words := queryWords(terms)
	// A query in words asks what a place says, not what it is called.
	inWords := len(exact) == 0 && len(words) > 1 && len(terms) == 1
	if inWords {
		blocks, held, partly, err := e.blocks(ctx, s, words, query)
		if err != nil {
			return nil, err
		}
		if partly {
			a.Notes = append(a.Notes, "too much here to rank all of it; narrow with --path or --lang")
		}
		if held > len(blocks) {
			a.Notes = append(a.Notes, fmt.Sprintf("best %d of %d places holding these words; narrow with --path or --lang", len(blocks), held))
		}
		for _, bl := range blocks {
			key := bl.path + ":" + itoa(bl.start) + "-" + itoa(bl.end)
			if shown[key] {
				continue
			}
			shown[key] = true
			likely = append(likely, Entry{
				Section: sectionBlocks, Certainty: Likely, Path: bl.path, Start: bl.start, End: bl.end,
				Text: clean(bl.title), Differs: e.differs[bl.path], Hash: e.files[bl.path].Hash,
				handle: e.place(bl.path, bl.start, bl.end, bl.name, bl.recv, read(bl.path)),
			})
		}
	} else if len(terms) == 1 {
		limit := rankedLimit
		if len(exact) > 0 {
			limit = likelyAside + len(exact)
		}
		defs, err := e.ix.Ranked(ctx, words, true, limit)
		if err != nil {
			return nil, err
		}
		for _, d := range defs {
			add(&likely, d, Likely, sectionLikely)
		}
		// Production code before tests, otherwise the order of the score.
		sort.SliceStable(likely, func(i, j int) bool {
			return !testPathRe.MatchString(likely[i].Path) && testPathRe.MatchString(likely[j].Path)
		})
	}

	var text []Entry
	if s.kind(kindText) && (!inWords || len(likely) == 0) {
		var err error
		if text, err = e.textHits(ctx, s, terms, exact); err != nil {
			return nil, err
		}
	}
	if inWords {
		// The sentence itself, if it stands somewhere (an error message).
		phrase, err := e.textHits(ctx, s, []string{query}, nil)
		if err != nil {
			return nil, err
		}
		text = phrase
	}

	var all []Entry
	switch {
	case len(exact) > 0:
		if len(likely) > likelyAside {
			likely = likely[:likelyAside]
		}
		all = append(append(append(all, exact...), text...), likely...)
	case inWords:
		// A literal hit of the whole sentence outranks a place holding its words.
		all = append(append(all, text...), likely...)
	default:
		all = append(append(all, likely...), text...)
	}
	terms = append([]string(nil), terms...)
	e.addBodies(all, read, terms, words, budget*3/5, inWords)
	e.findNotes(a, s, terms, all)
	return all, nil
}

func budgetOr(b, def int) int {
	if b > 0 {
		return b
	}
	return def
}

// findNotes says what the search could not do.
func (e *Engine) findNotes(a *Answer, s *scope, terms []string, all []Entry) {
	searched, withheld := 0, []string{}
	for _, f := range e.state.Files {
		if !s.path(f.Path) {
			continue
		}
		if f.Skip == "" {
			searched++
		} else if f.Skip == repo.SkipSecret {
			for _, t := range terms {
				if strings.Contains(strings.ToLower(f.Path), strings.ToLower(t)) {
					withheld = append(withheld, f.Path)
					break
				}
			}
		}
	}
	for _, p := range withheld[:min(len(withheld), maxWithheld)] {
		a.Notes = append(a.Notes, shown(p)+": "+repo.SkipSecret+", content not searched")
	}
	if len(all) == 0 {
		a.Notes = append(a.Notes, "no match in "+itoa(searched)+" searched files")
		longest := ""
		for _, w := range queryWords(terms) {
			if len(w) > len(longest) {
				longest = w
			}
		}
		if longest != "" && (len(terms) != 1 || !strings.EqualFold(terms[0], longest)) {
			a.hint = command("find", a.repoFlag) + longest
		}
	}
}

type lineHit struct {
	line int
	text string
}

type fileHits struct {
	path string
	hits []lineHit
	more int // matching lines beyond the ones kept
}

// matcher says whether a line matches.
type matcher func(line, lower string) bool

func literalMatcher(terms []string, wholeWord bool) matcher {
	return func(line, lower string) bool {
		for _, t := range terms {
			hay, needle := line, t
			if strings.ToLower(t) == t { // smart case
				hay = lower
			}
			for from := 0; ; {
				i := strings.Index(hay[from:], needle)
				if i < 0 {
					break
				}
				i += from
				if !wholeWord || (boundary(hay, i-1) && boundary(hay, i+len(needle))) {
					return true
				}
				from = i + 1
			}
		}
		return false
	}
}

func boundary(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return true
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	c, _ := utf8.DecodeRuneInString(s[i:])
	return c != '_' && !unicode.IsLetter(c) && !unicode.IsDigit(c)
}

// scan reads the files in scope and returns the matching lines. A file that
// holds none of the terms anywhere is not taken apart into lines.
func (e *Engine) scan(ctx context.Context, s *scope, terms []string, m matcher) ([]fileHits, error) {
	needles, folded := make([][]byte, len(terms)), make([]bool, len(terms))
	for i, t := range terms {
		needles[i], folded[i] = []byte(t), strings.ToLower(t) == t // smart case
	}
	paths := e.searched(s)
	found := make([]fileHits, len(paths))
	var kept atomic.Int64
	err := e.each(ctx, paths, func() func(int, []byte) {
		var low []byte
		return func(i int, src []byte) {
			low = lower(low, src)
			held := false
			for j, n := range needles {
				if folded[j] {
					held = held || bytes.Contains(low, n)
				} else {
					held = held || bytes.Contains(src, n)
				}
			}
			if !held {
				return
			}
			n := 0
			lowRest := string(low)
			for rest := string(src); rest != ""; {
				var line, lowLine string
				line, rest, _ = strings.Cut(rest, "\n")
				lowLine, lowRest, _ = strings.Cut(lowRest, "\n")
				n++
				if m(line, lowLine) {
					full := len(found[i].hits) == maxTextPerFile
					if full || (len(found[i].hits) > 0 && kept.Add(1) > maxTextHits) {
						found[i].more++
						continue
					}
					found[i].path = paths[i]
					// Copied: a piece of the file would keep all of it.
					line = strings.TrimLeft(line, " \t")
					found[i].hits = append(found[i].hits, lineHit{n, strings.Clone(line[:min(len(line), maxKeptLine)])})
				}
			}
		}
	})
	out := found[:0]
	for _, f := range found {
		if f.path != "" {
			out = append(out, f)
		}
	}
	return out, err
}

// searched lists the files in scope whose content is searched.
func (e *Engine) searched(s *scope) []string {
	var paths []string
	for _, f := range e.state.Files {
		if f.Skip == "" && s.path(f.Path) {
			paths = append(paths, f.Path)
		}
	}
	return paths
}

// each reads the files, several at a time, and hands every content to a
// function made once per worker. The bytes are only good during the call.
func (e *Engine) each(ctx context.Context, paths []string, worker func() func(i int, src []byte)) error {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range repo.Workers() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := e.repo.Cursor()
			defer c.Close()
			do := worker()
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(paths) {
					return
				}
				if src, err := c.Read(paths[i]); err == nil {
					guarded(do, i, src)
				}
			}
		}()
	}
	wg.Wait()
	return ctx.Err()
}

// guarded keeps a fault on one hostile file from ending a server.
func guarded(do func(int, []byte), i int, src []byte) {
	defer func() { _ = recover() }()
	do(i, src)
}

// rank orders files: production code, other files, notes, tests, changelogs.
func rank(p string) int {
	switch {
	case strings.HasPrefix(strings.ToLower(path.Base(p)), "changelog"):
		return 4
	case testPathRe.MatchString(p):
		return rankTest
	case repo.Lang(p) == repo.LangMarkdown:
		return 2
	case repo.Lang(p) == repo.LangText:
		return 1
	}
	return 0
}

func (e *Engine) textHits(ctx context.Context, s *scope, terms []string, exact []Entry) ([]Entry, error) {
	ident := true
	for _, t := range terms {
		ident = ident && identRe.MatchString(t)
	}
	section := sectionText
	found, err := e.scan(ctx, s, terms, literalMatcher(terms, ident))
	if err != nil {
		return nil, err
	}
	if len(found) == 0 && ident {
		if found, err = e.scan(ctx, s, terms, literalMatcher(terms, false)); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return rank(found[i].path) < rank(found[j].path) })

	var out []Entry
	for _, f := range found {
		defs, err := e.ix.Symbols(ctx, f.path)
		if err != nil {
			return nil, err
		}
		var lines []string
		at := map[*index.Def]int{} // enclosing definition -> entry
		first := -1                // the entry of this file
		for _, h := range withoutImports(f.hits) {
			d := enclosing(defs, h.line)
			if d != nil && isListed(exact, f.path, d.Start) {
				continue // inside a definition that is listed above
			}
			// A test file is one line: which file covers it is the question.
			if rank(f.path) == rankTest && first >= 0 {
				addLine(&out[first], h.line)
				continue
			}
			if i, ok := at[d]; d != nil && ok {
				addLine(&out[i], h.line)
				continue
			}
			if lines == nil {
				lines, _ = e.lines(f.path)
			}
			var start, end int
			var name, recv, label string
			if d != nil {
				start, end, name, recv = d.DocStart, d.End, d.Name, d.Recv
				label = "in " + clip(qualified(d.Recv, d.Name), labelChars) + ": "
				at[d] = len(out)
			} else {
				start, end = max(1, h.line-3), min(len(lines), h.line+8)
			}
			if first < 0 {
				first = len(out)
			}
			out = append(out, Entry{
				Section: section, Certainty: NotChecked, Path: f.path, Lines: []int{h.line}, Start: start, End: end,
				Text: clean(label + parse.Clip(h.text, mentionChars)), Differs: e.differs[f.path], Hash: e.files[f.path].Hash,
				handle: e.place(f.path, start, end, name, recv, lines),
			})
		}
		if f.more > 0 && first >= 0 {
			out[len(out)-1].Extra += f.more
		}
	}
	return out, nil
}

func addLine(en *Entry, n int) {
	if len(en.Lines) < maxLinesShown {
		en.Lines = append(en.Lines, n)
		return
	}
	en.Extra++
}

// withoutImports drops import lines of a file that also uses the name: they
// say nothing the use does not.
func withoutImports(hits []lineHit) []lineHit {
	var used []lineHit
	for _, h := range hits {
		if !importRe.MatchString(h.text) {
			used = append(used, h)
		}
	}
	if len(used) == 0 {
		return hits
	}
	return used
}

func isListed(entries []Entry, p string, line int) bool {
	for _, en := range entries {
		if en.Path == p && en.Start == line {
			return true
		}
	}
	return false
}

func qualified(recv, name string) string {
	if recv == "" {
		return name
	}
	return recv + "." + name
}

// enclosing is the innermost definition holding the line.
func enclosing(defs []index.Def, line int) *index.Def {
	var best *index.Def
	for i := range defs {
		d := &defs[i]
		if d.DocStart <= line && line <= d.End && (best == nil || d.End-d.DocStart <= best.End-best.DocStart) {
			best = d
		}
	}
	return best
}
