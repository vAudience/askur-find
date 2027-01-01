// SPDX-License-Identifier: AGPL-3.0-only

// Package search answers the three code questions — where is it (Find), show me
// that place (Open), what is in here (Map) — within a token budget. Everything
// found is data from the searched tree; nothing in it is ever acted on.
package search

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"strconv"
	"strings"

	"github.com/vAudience/askur-find/code/index"
	"github.com/vAudience/askur-find/code/repo"
	"github.com/vAudience/askur-find/internal/visible"
)

// Certainty of an entry.
const (
	Exact      = "exact"       // a parsed definition with this name
	Likely     = "likely"      // found by words of the name, doc line or signature
	NotChecked = "not checked" // a text match; what it is was not analysed
)

// Default token budgets.
// One answer that is enough saves a step, and every step reads the whole
// conversation again; the budgets allow for bodies.
const (
	BudgetFind     = 1100
	BudgetFindEach = 700 // per query when several are asked at once
	BudgetMap      = 1200
	BudgetOpen     = 2000
	BudgetOpenEach = 800 // added per further place
	budgetCeiling  = 6000
)

const (
	charsPerToken = 4
	handleLen     = 4
	handleMax     = 12
	maxLineChars  = 240
	morePrefix    = "m"
)

// Entry is one line of an answer.
type Entry struct {
	Section   string   `json:"section,omitempty"` // heading the line stands under
	Handle    string   `json:"handle,omitempty"`
	Certainty string   `json:"certainty,omitempty"`
	Path      string   `json:"path,omitempty"` // as it is, so that it can be opened; visible.WriteJSON escapes it
	Start     int      `json:"start,omitempty"`
	End       int      `json:"end,omitempty"`
	Lines     []int    `json:"lines,omitempty"` // matching lines of a text hit
	Text      string   `json:"text"`
	Body      []string `json:"body,omitempty"` // numbered lines shown with the hit
	Clipped   bool     `json:"body_clipped,omitempty"`
	Differs   bool     `json:"differs_from_commit,omitempty"`
	Hash      string   `json:"content,omitempty"`
	Extra     int      `json:"more_lines,omitempty"` // matching lines not named

	handle *index.Handle
}

// Answer is what a command says.
type Answer struct {
	Commit  string   `json:"commit"`
	Differs int      `json:"files_differing"`
	Notes   []string `json:"notes,omitempty"`
	Entries []Entry  `json:"entries"`
	Omitted int      `json:"omitted,omitempty"`
	OmitTok int      `json:"omitted_tokens,omitempty"`
	More    string   `json:"more,omitempty"` // handle for the rest
	Next    string   `json:"next,omitempty"` // the command to type next

	cmd    string // the command an answer continues with
	hint   string // the next step when nothing was cut
	source bool   // entries are numbered source lines

	repoFlag string
}

// page is what did not fit: line numbers for an open, else entries.
type page struct {
	Source    bool
	Cmd       string
	Stretches []stretch
	Entries   []storedEntry
}

// maxRest bounds the entries kept for --more.
const maxRest = 500

// Engine is an opened repository with its index, brought up to date.
type Engine struct {
	repo    *repo.Repo
	ix      *index.Index
	state   *repo.State
	files   map[string]repo.File
	differs map[string]bool
	loaded  map[string][]string
	spans   map[spot]string // digests of places already looked at

	repoFlag string // " --repo DIR" for the commands answers name
}

// spot is lines start..end of a file.
type spot struct {
	path       string
	start, end int
}

// Open opens dir and refreshes its index. wholeRepo widens a directory inside a
// work tree to the work tree.
func Open(ctx context.Context, dir string, wholeRepo bool) (*Engine, error) {
	r, err := repo.Open(ctx, dir, wholeRepo)
	if err != nil {
		return nil, err
	}
	ix, err := index.Open(ctx, r)
	if err != nil {
		_ = r.Close()
		return nil, err
	}
	e := &Engine{repo: r, ix: ix, files: map[string]repo.File{}, differs: map[string]bool{}, loaded: map[string][]string{}, spans: map[spot]string{}}
	if e.state, err = ix.Refresh(ctx, r); index.Damaged(err) {
		if err = ix.Discard(ctx); err == nil {
			if e.ix, err = index.Open(ctx, r); err == nil {
				e.state, err = e.ix.Refresh(ctx, r)
			}
		}
	}
	if err != nil {
		e.Close()
		return nil, err
	}
	for _, f := range e.state.Files {
		e.files[f.Path] = f
	}
	for _, p := range e.state.Differs {
		e.differs[p] = true
	}
	return e, nil
}

// With opens dir, asks, and closes. An index found damaged, while it is
// brought up to date or by the question itself, is thrown away and built again,
// and the question asked once more.
func With(ctx context.Context, dir string, wholeRepo bool, ask func(*Engine) (*Answer, error)) (*Answer, error) {
	for again := false; ; again = true {
		e, err := Open(ctx, dir, wholeRepo)
		if err != nil {
			return nil, err
		}
		a, err := ask(e)
		if again || !index.Damaged(err) {
			e.Close()
			return a, err
		}
		err = e.ix.Discard(ctx)
		e.Close()
		if err != nil {
			return nil, err
		}
	}
}

// Close releases the engine.
func (e *Engine) Close() {
	if e.ix != nil {
		_ = e.ix.Close()
	}
	_ = e.repo.Close()
}

// Root is the directory searched.
func (e *Engine) Root() string { return e.repo.Root }

func (e *Engine) answer() *Answer {
	a := &Answer{Commit: e.state.Commit, Differs: len(e.state.Differs), Entries: []Entry{}, repoFlag: e.repoFlag}
	if e.state.Dropped > 0 {
		a.Notes = append(a.Notes, fmt.Sprintf("%d ignore rules were not applied, so files they name may be shown; the first: %s", e.state.Dropped, clean(e.state.FirstDrop)))
	}
	if e.repo.Elsewhere {
		a.Notes = append(a.Notes, "git's configuration puts the work tree of this directory elsewhere: read as a plain directory, with the ignore files in it")
	}
	if e.state.Inner > 0 {
		a.Notes = append(a.Notes, fmt.Sprintf("%d repositories in here were read as plain directories, with the ignore files in them; to follow all of git's rules search one with --repo DIR", e.state.Inner))
	}
	if len(e.state.Files) == 0 && e.state.Excluded > 0 {
		a.Notes = append(a.Notes, "everything here is kept out by ignore rules, in this directory or above it")
	}
	if e.state.Cut > 0 {
		a.Notes = append(a.Notes, fmt.Sprintf("%d files beyond the file limit were not looked at", e.state.Cut))
	}
	if e.state.Sparse > 0 {
		a.Notes = append(a.Notes, fmt.Sprintf("not searched, %d files not checked out (sparse checkout)", e.state.Sparse))
	}
	if e.state.Deep > 0 {
		a.Notes = append(a.Notes, fmt.Sprintf("%d directories nested too deeply were not looked into", e.state.Deep))
	}
	return a
}

// clean removes what is hidden or could steer a terminal, and bounds a line.
func clean(s string) string {
	s = visible.Line(s)
	if len(s) > maxLineChars {
		cut := maxLineChars
		for cut > 0 && s[cut]&0xC0 == 0x80 {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}

func tokens(s string) int { return (len(s) + charsPerToken) / charsPerToken }

func span(start, end int) string {
	if end <= start {
		return strconv.Itoa(start)
	}
	return strconv.Itoa(start) + "-" + strconv.Itoa(end)
}

// line renders one entry as text.
func (a *Answer) line(en *Entry) string {
	if a.source {
		return strconv.Itoa(en.Start) + "\t" + en.Text
	}

	var b strings.Builder
	if en.Handle != "" {
		b.WriteString(en.Handle + "  ")
	}
	if en.Path != "" {
		b.WriteString(shown(en.Path))
		switch {
		case len(en.Lines) > 0:
			nums := make([]string, len(en.Lines))
			for i, n := range en.Lines {
				nums[i] = strconv.Itoa(n)
			}
			b.WriteString(":" + strings.Join(nums, ","))
			if en.Extra > 0 {
				b.WriteString("+" + strconv.Itoa(en.Extra))
			}
		case en.Start > 0:
			b.WriteString(":" + span(en.Start, en.End))
		}
		if en.Differs {
			b.WriteString("*")
		}
		b.WriteString("  ")
	}
	b.WriteString(en.Text)
	for _, l := range en.Body {
		b.WriteString("\n" + l)
	}
	return b.String()
}

// Render is the text form: state of the tree, notes, entries, what was left out.
func (a *Answer) Render() string {
	var b strings.Builder
	switch {
	case a.Commit == "":
		b.WriteString("no commit")
	case a.Differs == 0:
		b.WriteString("commit " + a.Commit + ", files as committed")
	default:
		fmt.Fprintf(&b, "commit %s, %d files differ (*)", a.Commit, a.Differs)
	}
	b.WriteByte('\n')
	for _, n := range a.Notes {
		b.WriteString(n + "\n")
	}
	section := ""
	for i := range a.Entries {
		if s := a.Entries[i].Section; s != section {
			section = s
			b.WriteString("— " + s + "\n")
		}
		b.WriteString(a.line(&a.Entries[i]) + "\n")
	}
	if a.Omitted > 0 {
		fmt.Fprintf(&b, "… %d more (~%d tokens)\n", a.Omitted, a.OmitTok)
	}
	if a.Next != "" {
		b.WriteString("next: " + a.Next + "\n")
	}
	return b.String()
}

// fit keeps the entries that fit the budget, keeps the rest for --more,
// gives the kept entries their handles and names the next command.
func (e *Engine) fit(ctx context.Context, a *Answer, all []Entry, budget int) (*Answer, error) {
	used, n := 0, 0
	for ; n < len(all); n++ {
		t := tokens(a.line(&all[n])) + 2 // handle
		if n > 0 && used+t > budget {
			break
		}
		used += t
	}
	a.Entries = all[:n]
	if err := e.saveHandles(ctx, a.Entries); err != nil {
		return nil, err
	}
	if rest := all[n:]; len(rest) > 0 {
		var key strings.Builder
		for i := range rest {
			a.Omitted++
			a.OmitTok += tokens(a.line(&rest[i]))
			fmt.Fprintf(&key, "%s|%s|%d|%v|%s\n", rest[i].Path, rest[i].Hash, rest[i].Start, rest[i].Lines, rest[i].Text)
		}
		a.More = e.pageID(a.cmd, key.String())
		kept := page{Cmd: a.cmd}
		for _, en := range rest[:min(len(rest), maxRest)] {
			en.Body, en.Clipped = nil, false
			kept.Entries = append(kept.Entries, storedEntry{Entry: en, Place: en.handle})
		}
		if err := e.ix.SavePage(ctx, a.More, kept); err != nil {
			return nil, err
		}
	}
	a.Next = a.next()
	return a, nil
}

// next is the command that continues an answer: the rest of a cut body first,
// then what did not fit, then a look at the first hit not yet shown.
func (a *Answer) next() string {
	if a.source {
		if a.More != "" {
			return command("open", a.repoFlag) + "--more " + a.More
		}
		return a.hint
	}
	var cut, unshown []string
	for i := range a.Entries {
		en := &a.Entries[i]
		switch {
		case en.Handle == "":
		case en.Clipped:
			cut = append(cut, en.Handle)
		case len(en.Body) == 0:
			unshown = append(unshown, en.Handle)
		}
	}
	switch {
	case len(cut) > 0:
		cmd := command("open", a.repoFlag) + strings.Join(cut[:min(2, len(cut))], " ")
		if a.More != "" {
			cmd += "   (more hits: " + command(a.cmd, a.repoFlag) + "--more " + a.More + ")"
		}
		return cmd
	case a.More != "":
		return command(a.cmd, a.repoFlag) + "--more " + a.More
	case len(unshown) > 0:
		return command("open", a.repoFlag) + strings.Join(unshown[:min(3, len(unshown))], " ") + "   (only if the lines above do not answer it)"
	}
	return a.hint
}

type storedEntry struct {
	Entry
	Place *index.Handle
}

// More continues an answer. Lines of a file that changed meanwhile are not
// shown; hits in it are marked.
func (e *Engine) More(ctx context.Context, id string, budget int) (*Answer, error) {
	if err := checkArgs("--more handles", 1, []string{id}); err != nil {
		return nil, err
	}
	budget = min(budget, MaxBudget)
	var s page
	ok, err := e.ix.Page(ctx, id, &s)
	if err != nil {
		return nil, err
	}
	a := e.answer()
	if !ok {
		a.Notes = append(a.Notes, "no such rest: "+clean(id)+" (run the query again)")
		return a, nil
	}
	a.source, a.cmd = s.Source, s.Cmd
	if s.Source {
		return e.fitSource(ctx, a, s.Stretches, budget)
	}
	var all []Entry
	for _, se := range s.Entries {
		en := se.Entry
		en.handle = se.Place
		if en.Hash != "" && e.files[en.Path].Hash != en.Hash {
			// The line kept from before is no longer the file's: not repeated.
			en.Text, en.handle, en.Lines, en.Start, en.Extra = "(file changed since; ask again)", nil, nil, 0, 0
		}
		all = append(all, en)
	}
	return e.fit(ctx, a, all, budget)
}

var handleEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return strings.ToLower(handleEncoding.EncodeToString(sum[:]))
}

func (e *Engine) saveHandles(ctx context.Context, entries []Entry) error {
	var hs []*index.Handle
	for i := range entries {
		if h := entries[i].handle; h != nil {
			hs = append(hs, h)
		}
	}
	err := e.ix.SaveHandles(ctx, hs, func(h *index.Handle) []string {
		d := digest(fmt.Sprintf("%s\x00%s\x00%s\x00%d-%d", e.repo.Root, h.Path, h.Hash, h.Start, h.End))
		var out []string
		for n := handleLen; n <= handleMax; n++ {
			out = append(out, d[:n])
		}
		return out
	})
	if err != nil {
		return err
	}
	for i := range entries {
		if h := entries[i].handle; h != nil {
			entries[i].Handle = h.ID
		}
	}
	return nil
}

// lines reads a searched file as lines.
func (e *Engine) lines(path string) ([]string, bool) {
	src, err := e.repo.Read(path)
	if err != nil || e.repo.HashBytes(src) != e.files[path].Hash {
		return nil, false
	}
	return strings.Split(strings.TrimSuffix(string(src), "\n"), "\n"), true
}

// place makes the handle data for lines start..end of a searched file.
func (e *Engine) place(path string, start, end int, name, recv string, lines []string) *index.Handle {
	h := &index.Handle{Path: path, Hash: e.files[path].Hash, Start: start, End: end, Name: name, Recv: recv}
	if start >= 1 && end <= len(lines) && start <= end {
		h.Span = e.spanDigest(path, start, end, lines)
	}
	return h
}

// spanDigest names what the lines hold. Kept, because any number of names may
// stand over the same long stretch.
func (e *Engine) spanDigest(path string, start, end int, lines []string) string {
	at := spot{path, start, end}
	d, ok := e.spans[at]
	if !ok {
		d = digest(strings.Join(lines[start-1:end], "\n"))
		e.spans[at] = d
	}
	return d
}
