// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"context"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/vAudience/askur-find/code/index"
	"github.com/vAudience/askur-find/code/repo"
)

var (
	handleRe    = regexp.MustCompile(`^[a-z2-7]{4,12}$`)
	lineRangeRe = regexp.MustCompile(`^(.*?):(\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)$`)
)

const (
	lineContext = 10
	nextStretch = 40
	maxChoices  = 30
)

func itoa(n int) string { return strconv.Itoa(n) }

// Open shows places: handles, path#name, path:from-to[,from-to], whole files.
// Several are answered together.
func (e *Engine) Open(ctx context.Context, budget int, refs ...string) (*Answer, error) {
	if err := checkArgs("places", MaxRefs, refs); err != nil {
		return nil, err
	}
	budget = min(budget, MaxBudget)
	a := e.answer()
	a.cmd, a.source = "open", true
	var all []stretch
	// place1 overwrites the hint; the last place decides it.
	for _, ref := range refs {
		part, err := e.place1(ctx, a, ref)
		if err != nil {
			return nil, err
		}
		all = append(all, part...)
	}
	if budget <= 0 {
		budget = min(budgetCeiling, BudgetOpen+BudgetOpenEach*(len(refs)-1))
	}
	if len(all) == 0 {
		a.source = false
		a.Next = a.next()
		return a, nil
	}
	return e.fitSource(ctx, a, all, budget)
}

// place1 collects the lines of one reference; what cannot be shown is noted.
func (e *Engine) place1(ctx context.Context, a *Answer, ref string) ([]stretch, error) {
	if handleRe.MatchString(ref) {
		h, err := e.ix.Handle(ctx, ref)
		if err != nil {
			return nil, err
		}
		if h != nil {
			return e.openHandle(ctx, a, h)
		}
	}
	// "#" and ":" may be part of a file's name: a file of exactly that name
	// comes before the meaning they have in a reference.
	m := lineRangeRe.FindStringSubmatch(ref)
	if e.named(ref) {
		m = nil
	} else if m == nil || !e.named(m[1]) {
		if i := e.nameStart(ref); i >= 0 {
			return e.openName(ctx, a, ref[:i], ref[i+1:])
		}
	}
	var ranges [][2]int
	if m != nil {
		ref = m[1]
		asked := strings.Split(m[2], ",")
		if len(asked) > maxRanges {
			a.Notes = append(a.Notes, "only the first "+itoa(maxRanges)+" line ranges are shown")
			asked = asked[:maxRanges]
		}
		for _, r := range asked {
			f, t, isRange := strings.Cut(r, "-")
			from, _ := strconv.Atoi(f)
			to, _ := strconv.Atoi(t)
			if !isRange {
				from, to = from-lineContext, from+lineContext
			}
			ranges = append(ranges, [2]int{from, to})
		}
	}
	p, ok := e.resolve(a, ref)
	if !ok {
		return nil, nil
	}
	lines, ok := e.load(p)
	if !ok {
		a.Notes = append(a.Notes, shown(p)+" could not be read")
		return nil, nil
	}
	if len(ranges) == 0 {
		ranges = [][2]int{{1, len(lines)}}
	}
	var out []stretch
	for _, r := range ranges {
		from, to := max(1, r[0]), min(len(lines), r[1])
		if from > to {
			a.Notes = append(a.Notes, shown(p)+" has "+itoa(len(lines))+" lines; nothing at "+span(r[0], r[1]))
			continue
		}
		out = append(out, e.stretchOf(p, from, to))
		a.hint = ""
		if to < len(lines) {
			a.hint = a.suggest("open", p, ":"+span(to+1, min(len(lines), to+nextStretch))+"   (the lines after)")
		}
	}
	return out, nil
}

// named says whether a file has exactly this path.
func (e *Engine) named(ref string) bool {
	_, ok := e.files[path.Clean(ref)]
	return ok
}

// nameStart is the "#" between a file and a name in it: the first behind which
// stands a file, else the first of all; -1 without one.
func (e *Engine) nameStart(ref string) int {
	for i, c := range ref {
		if c == '#' && e.named(ref[:i]) {
			return i
		}
	}
	return strings.IndexByte(ref, '#')
}

// resolve finds the file a caller means: from the root, or by its path's end.
func (e *Engine) resolve(a *Answer, ref string) (string, bool) {
	ref = strings.TrimPrefix(path.Clean(ref), "./")
	f, ok := e.files[ref]
	if !ok {
		var found []string
		for _, c := range e.state.Files {
			if strings.HasSuffix(c.Path, "/"+ref) {
				found = append(found, c.Path)
				f = c
			}
		}
		if len(found) != 1 {
			if len(found) == 0 {
				a.Notes = append(a.Notes, "no file or handle "+clean(ref)+" here (find NAME searches)")
			} else {
				a.Notes = append(a.Notes, "several files end in "+clean(ref)+": "+clean(strings.Join(quoted(found[:min(len(found), maxChoices)]), " ")))
			}
			return "", false
		}
		ref = found[0]
	}
	if f.Skip != "" {
		a.Notes = append(a.Notes, shown(ref)+": not shown ("+f.Skip+")")
		return "", false
	}
	return ref, true
}

// openHandle shows exactly the place of the handle, or says that it changed.
func (e *Engine) openHandle(ctx context.Context, a *Answer, h *index.Handle) ([]stretch, error) {
	f, ok := e.files[h.Path]
	var lines []string
	if ok && f.Skip == "" {
		lines, ok = e.load(h.Path)
	}
	if !ok || f.Skip != "" {
		a.Notes = append(a.Notes, "handle "+h.ID+": "+shown(h.Path)+" is gone or no longer shown")
		return nil, nil
	}
	if h.Name != "" {
		a.hint = a.suggest("find", h.Name, "   (who mentions it)")
	}
	if f.Hash == h.Hash {
		return []stretch{e.stretchOf(h.Path, max(1, h.Start), min(len(lines), h.End))}, nil
	}
	var now []index.Def
	if h.Name != "" {
		defs, err := e.ix.Symbols(ctx, h.Path)
		if err != nil {
			return nil, err
		}
		for _, d := range defs {
			if d.Name == h.Name && d.Recv == h.Recv {
				now = append(now, d)
			}
		}
	}
	// The same lines under the same name: the file changed, the place did not.
	now = onePerPlace(now)
	for _, d := range now {
		if within(d, lines) && e.spanDigest(h.Path, d.DocStart, d.End, lines) == h.Span {
			a.Notes = append(a.Notes, "file changed; this definition is unchanged, now at "+span(d.DocStart, d.End))
			return []stretch{e.stretchOf(h.Path, d.DocStart, d.End)}, nil
		}
	}
	a.Notes = append(a.Notes, "handle "+h.ID+": the content of "+shown(h.Path)+" has changed since; not shown")
	a.hint = a.suggest("find", h.Name, "")
	for _, d := range now {
		a.hint = a.suggest("open", d.Path, ":"+span(d.DocStart, d.End))
		a.Notes = append(a.Notes, "  now "+shown(d.Path)+":"+span(d.DocStart, d.End)+"  "+clean(d.Signature))
	}
	return nil, nil
}

// onePerPlace drops definitions that repeat the name and lines of another.
func onePerPlace(defs []index.Def) []index.Def {
	type key struct {
		recv, name string
		start, end int
	}
	seen := map[key]bool{}
	var out []index.Def
	for _, d := range defs {
		if k := (key{d.Recv, d.Name, d.DocStart, d.End}); !seen[k] {
			seen[k] = true
			out = append(out, d)
		}
	}
	return out
}

// within says whether a definition's lines are lines of the file.
func within(d index.Def, lines []string) bool {
	return 1 <= d.DocStart && d.DocStart <= d.End && d.End <= len(lines)
}

func quoted(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = shown(p)
	}
	return out
}

func (e *Engine) openName(ctx context.Context, a *Answer, file, name string) ([]stretch, error) {
	p, ok := e.resolve(a, file)
	if !ok {
		return nil, nil
	}
	defs, err := e.ix.Symbols(ctx, p)
	if err != nil {
		return nil, err
	}
	lines, ok := e.load(p)
	if !ok {
		a.Notes = append(a.Notes, shown(p)+" could not be read")
		return nil, nil
	}
	var out []stretch
	a.hint = a.suggest("find", name, "   (who mentions it)")
	for _, d := range onePerPlace(defs) {
		if (d.Name == name || qualified(d.Recv, d.Name) == name) && within(d, lines) {
			out = append(out, e.stretchOf(p, d.DocStart, d.End))
		}
	}
	if len(out) == 0 {
		why := "no definition " + clean(name) + " in " + shown(p)
		if !parsed(repo.Lang(p)) {
			why += " (no parser for this file: find searches it as text)"
		}
		a.Notes = append(a.Notes, why)
	}
	return out, nil
}
