// SPDX-License-Identifier: AGPL-3.0-only

package main

// Code search: map, open, find. They work on any directory or git work tree and
// need no .askur-find.config.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"unicode"

	"github.com/vAudience/askur-find/code/search"
)

const (
	cmdMap  = "map"
	cmdOpen = "open"
	cmdFind = "find"

	gcPercent = 400
	// Above this the collector works harder instead of letting the heap grow.
	// A soft limit: it ends nothing.
	memoryLimit = 600 << 20
	envMemLimit = "GOMEMLIMIT" // the caller's own, which wins
)

// tuneMemory is for a process of code search: collect rarely while small,
// always once large.
func tuneMemory() {
	debug.SetGCPercent(gcPercent)
	if os.Getenv(envMemLimit) == "" {
		debug.SetMemoryLimit(memoryLimit)
	}
}

type codeFlags struct {
	repo, path, lang, kind, since, more string
	budget                              int
	json                                bool
}

// parseCodeArgs accepts flags before, between and after the arguments.
func parseCodeArgs(cmd string, args []string) (*codeFlags, []string, error) {
	f := &codeFlags{}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.StringVar(&f.repo, "repo", "", "directory to search (default: the work tree around the current directory)")
	fs.IntVar(&f.budget, "budget", 0, "token budget of the answer")
	fs.StringVar(&f.more, "more", "", "continue an answer")
	fs.BoolVar(&f.json, "json", false, "JSON output")
	if cmd == cmdFind {
		fs.StringVar(&f.path, "path", "", "comma-separated path prefixes or globs")
		fs.StringVar(&f.lang, "lang", "", "comma-separated: go, ts, py, md")
		fs.StringVar(&f.kind, "kind", "", "comma-separated: func,method,type,struct,interface,const,var,section,text")
		fs.StringVar(&f.since, "since", "", "only files changed since a commit, tag or date")
	}
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, nil, err
		}
		if args = fs.Args(); len(args) == 0 {
			return f, rest, nil
		}
		rest, args = append(rest, args[0]), args[1:]
	}
}

func runCode(ctx context.Context, cmd string, args []string) int {
	f, rest, err := parseCodeArgs(cmd, args)
	if err != nil {
		return exitUsage
	}
	if f.more == "" && len(rest) == 0 && cmd != cmdMap {
		fmt.Fprintln(os.Stderr, usageText)
		return exitUsage
	}
	tuneMemory()
	dir, whole := f.repo, false
	if dir == "" {
		dir, whole = ".", true
	}
	ans, err := search.With(ctx, dir, whole, func(eng *search.Engine) (*search.Answer, error) {
		if f.repo != "" {
			eng.SuggestRepo(f.repo)
		}
		return askCode(ctx, eng, cmd, f, rest)
	})
	if err != nil {
		return fail(cmd, f.json, err)
	}
	emit(os.Stdout, cmd, ans, f.json, func() string { return strings.TrimSuffix(ans.Render(), "\n") })
	return exitOK
}

// askCode puts the command's question to an opened tree.
func askCode(ctx context.Context, eng *search.Engine, cmd string, f *codeFlags, rest []string) (*search.Answer, error) {
	switch {
	case f.more != "":
		budget := f.budget
		if budget <= 0 {
			budget = map[string]int{cmdFind: search.BudgetFind, cmdMap: search.BudgetMap, cmdOpen: search.BudgetOpen}[cmd]
		}
		return eng.More(ctx, f.more, budget)
	case cmd == cmdFind:
		queries := splitQueries(rest)
		return eng.Find(ctx, search.FindRequest{
			Query: queries[0], More: queries[1:], Paths: splitList(f.path), Langs: splitList(f.lang),
			Kinds: splitList(f.kind), Since: f.since, Budget: f.budget,
		})
	case cmd == cmdOpen:
		if len(rest) == 0 {
			return nil, errors.New("open takes HANDLE, PATH, PATH#NAME or PATH:FROM-TO, one or more")
		}
		refs := make([]string, len(rest))
		for i, r := range rest {
			refs[i] = fromCwd(eng.Root(), r)
		}
		return eng.Open(ctx, f.budget, refs...)
	}
	target := "."
	if len(rest) > 0 {
		target = rest[0]
	}
	return eng.Map(ctx, fromCwd(eng.Root(), target), f.budget)
}

// splitQueries decides whether the arguments are one question or several. A
// quoted argument with a space, or arguments that all look like names in code
// (inner capital, underscore or dot), are one query each; plain words are one
// question.
func splitQueries(args []string) []string {
	quoted, names := false, true
	for _, a := range args {
		quoted = quoted || strings.ContainsAny(a, " \t")
		names = names && looksLikeName(a)
	}
	if len(args) > 1 && (quoted || names) {
		return args
	}
	return []string{strings.Join(args, " ")}
}

func looksLikeName(s string) bool {
	if strings.ContainsAny(s, "_.|") {
		return true
	}
	for i, r := range s {
		if i > 0 && unicode.IsUpper(r) {
			return true
		}
	}
	return false
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, commaSep)
}

// fromCwd turns a path that exists relative to the current directory into one
// relative to the root; anything else is taken as it is.
func fromCwd(root, ref string) string {
	file, suffix := ref, ""
	// The longest start of ref that is a file: a name may hold "#" or ":".
	for i := len(ref); i > 0; i = strings.LastIndexAny(ref[:i], "#:") {
		if _, err := os.Lstat(ref[:i]); err == nil {
			file, suffix = ref[:i], ref[i:]
			break
		}
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return ref
	}
	if _, err := os.Lstat(abs); err != nil {
		return ref
	}
	if real, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(real, filepath.Base(abs))
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ref
	}
	return filepath.ToSlash(rel) + suffix
}
