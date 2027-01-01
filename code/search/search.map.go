// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"context"
	"path"
	"sort"
	"strings"

	"github.com/vAudience/askur-find/code/index"
	"github.com/vAudience/askur-find/code/parse"
	"github.com/vAudience/askur-find/code/repo"
)

const (
	mapDocChars   = 60
	mapNamesChars = 110 // per file in a directory outline
)

// Map outlines a file (its definitions) or a directory (its files and their
// definitions' names, sub-directories summed up).
func (e *Engine) Map(ctx context.Context, target string, budget int) (*Answer, error) {
	if err := checkArgs("paths", 1, []string{target}); err != nil {
		return nil, err
	}
	budget = min(budgetOr(budget, BudgetMap), MaxBudget)
	a := e.answer()
	a.cmd = "map"
	e.nestedNotes(a)
	target = strings.TrimPrefix(path.Clean(target), "./")
	if f, ok := e.files[target]; ok {
		return e.mapFile(ctx, a, f, budget)
	}
	prefix := target + "/"
	if target == "." {
		prefix = ""
	}
	defs, cut, err := e.ix.Under(ctx, prefix)
	if err != nil {
		return nil, err
	}
	if cut {
		a.Notes = append(a.Notes, "too many definitions here: not every file shows its names (map a file)")
	}
	names := map[string][]string{}
	for _, d := range defs {
		if d.Recv == "" && d.Kind != parse.KindVar && d.Kind != parse.KindSection {
			names[d.Path] = append(names[d.Path], d.Name)
		}
	}
	var all []Entry
	dirs := map[string]int{}
	for _, f := range e.state.Files {
		rest, ok := strings.CutPrefix(f.Path, prefix)
		if !ok {
			continue
		}
		if sub, _, deeper := strings.Cut(rest, "/"); deeper {
			dirs[sub]++
			continue
		}
		text := ""
		switch {
		case f.Skip != "":
			text = "(" + f.Skip + ")"
		case len(names[f.Path]) > 0:
			text = parse.Clip(strings.Join(names[f.Path], " "), mapNamesChars)
		}
		all = append(all, Entry{Path: f.Path, Text: clean(text), Differs: e.differs[f.Path], Hash: f.Hash})
	}
	var subs []string
	for d := range dirs {
		subs = append(subs, d)
	}
	sort.Strings(subs)
	var head []Entry
	for _, d := range subs {
		head = append(head, Entry{Path: prefix + d + "/", Text: itoa(dirs[d]) + " files"})
	}
	if len(head)+len(all) == 0 {
		a.Notes = append(a.Notes, "nothing under "+clean(target))
	}
	sort.SliceStable(all, func(i, j int) bool { return rank(all[i].Path) < rank(all[j].Path) })
	if len(head) > 0 {
		a.hint = a.suggest("map", head[0].Path, "")
	} else if len(all) > 0 {
		a.hint = a.suggest("map", all[0].Path, "")
	}
	return e.fit(ctx, a, append(head, all...), budget)
}

func (e *Engine) mapFile(ctx context.Context, a *Answer, f repo.File, budget int) (*Answer, error) {
	if f.Skip != "" {
		a.Notes = append(a.Notes, shown(f.Path)+": "+f.Skip)
		return a, nil
	}
	defs, err := e.ix.Symbols(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	lines, _ := e.lines(f.Path)
	mark := ""
	if e.differs[f.Path] {
		mark = " (differs from commit)"
	}
	a.Notes = append(a.Notes, shown(f.Path)+", "+itoa(len(lines))+" lines"+mark)
	if !parsed(f.Lang) {
		a.Notes = append(a.Notes, "no parser for this file: no outline (find searches it as text)")
		return a, nil
	}
	var all []Entry
	for _, d := range defs {
		all = append(all, e.outline(d, lines))
	}
	return e.fit(ctx, a, all, budget)
}

func (e *Engine) outline(d index.Def, lines []string) Entry {
	text := d.Signature
	if d.Recv != "" && !strings.HasPrefix(text, "func") {
		text = "  " + text // an interface method, under its interface
	}
	if d.Doc != "" {
		text += " — " + parse.Clip(d.Doc, mapDocChars)
	}
	return Entry{
		Certainty: Exact, Start: d.Start, End: d.End, Text: span(d.Start, d.End) + "  " + clean(text), Hash: d.Hash,
		handle: e.place(d.Path, d.DocStart, d.End, d.Name, d.Recv, lines),
	}
}

// parsed says whether files of a language have an outline.
func parsed(lang string) bool { return lang != repo.LangText }
