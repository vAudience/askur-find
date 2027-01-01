// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vAudience/askur-find/code/repo"
	"github.com/vAudience/askur-find/code/search"
)

const (
	toolFind = "find"
	toolOpen = "open"
	toolMap  = "map"
)

var toolNames = []string{toolFind, toolOpen, toolMap}

// Server holds what was fixed at start.
type Server struct {
	version string
	roots   []string
}

// New fixes the roots. With no directory named, the work tree around the
// current one is the root; a named directory is taken as it is.
func New(ctx context.Context, version string, dirs []string) (*Server, error) {
	s := &Server{version: version}
	whole := len(dirs) == 0
	if whole {
		dirs = []string{"."}
	}
	for _, d := range dirs {
		r, err := repo.Open(ctx, d, whole)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d, err)
		}
		if !slices.Contains(s.roots, r.Root) {
			s.roots = append(s.roots, r.Root)
		}
		_ = r.Close()
	}
	return s, nil
}

// Roots are the directories that can be searched; the first is the default.
func (s *Server) Roots() []string { return s.roots }

// tools describes the three tools. Every byte here is read by the model in
// every session: keep it short.
func (s *Server) tools() []any {
	str := map[string]any{"type": "string"}
	list := map[string]any{"type": "array", "items": str}
	tool := func(name, description string, props map[string]any) any {
		props["more"] = map[string]any{"type": "string", "description": "rest of an earlier answer"}
		props["budget"] = map[string]any{"type": "integer", "description": "answer size in tokens"}
		if len(s.roots) > 1 {
			props["repo"] = map[string]any{"type": "string", "enum": s.roots, "description": "default: the first"}
		}
		return map[string]any{
			"name": name, "description": description,
			"inputSchema": map[string]any{"type": "object", "properties": props},
			"annotations": map[string]any{"readOnlyHint": true, "openWorldHint": false},
		}
	}
	return []any{
		tool(toolFind, "Search code and notes: ranked definitions and sections with their lines, then text hits. "+
			"A \"next: askur-find …\" line in any answer names the follow-up call (--more = argument more).",
			map[string]any{
				"queries": map[string]any{"type": "array", "items": str, "description": "names, or questions in words"},
				"path":    map[string]any{"type": "string", "description": "prefixes or globs, comma-separated"},
				"lang":    map[string]any{"type": "string", "description": "go,ts,py,md"},
				"kind":    map[string]any{"type": "string", "description": "func,method,type,struct,interface,const,var,section,text"},
				"since":   map[string]any{"type": "string", "description": "only files changed since a commit, tag or date"},
			}),
		tool(toolOpen, "Show lines. Each ref: a handle from find or map, path#name, path:from-to, or path.",
			map[string]any{"refs": list}),
		tool(toolMap, "Outline a directory (files and their definitions) or one file.",
			map[string]any{"path": str}),
	}
}

type arguments struct {
	Repo    string   `json:"repo"`
	More    string   `json:"more"`
	Budget  int      `json:"budget"`
	Queries []string `json:"queries"`
	Path    string   `json:"path"`
	Lang    string   `json:"lang"`
	Kind    string   `json:"kind"`
	Since   string   `json:"since"`
	Refs    []string `json:"refs"`
}

func parseArguments(raw json.RawMessage) (arguments, error) {
	var a arguments
	if len(raw) == 0 {
		return a, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return a, fmt.Errorf("bad arguments: %.200s", err)
	}
	return a, nil
}

func list(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// call runs one tool. The tree is looked at anew each time.
func (s *Server) call(ctx context.Context, name string, raw json.RawMessage) (text string, err error) {
	defer func() {
		if p := recover(); p != nil {
			text, err = "", fmt.Errorf("internal error in %s", name)
		}
	}()
	args, err := parseArguments(raw)
	if err != nil {
		return "", err
	}
	root := s.roots[0]
	if args.Repo != "" {
		if !slices.Contains(s.roots, args.Repo) {
			return "", errors.New("repo is not one of the roots this server was started with")
		}
		root = args.Repo
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	ans, err := search.With(ctx, root, false, func(eng *search.Engine) (*search.Answer, error) {
		if eng.Root() != root {
			return nil, errors.New("the root has moved since the server started")
		}
		if args.Repo != "" {
			eng.SuggestRepo(args.Repo)
		}
		return ask(ctx, eng, name, args)
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(ans.Render(), "\n"), nil
}

// ask puts the call to an opened tree.
func ask(ctx context.Context, eng *search.Engine, name string, args arguments) (*search.Answer, error) {
	switch {
	case args.More != "":
		budget := args.Budget
		if budget <= 0 {
			budget = map[string]int{toolFind: search.BudgetFind, toolMap: search.BudgetMap, toolOpen: search.BudgetOpen}[name]
		}
		return eng.More(ctx, args.More, budget)
	case name == toolFind:
		if len(args.Queries) == 0 {
			return nil, errors.New("find needs queries")
		}
		return eng.Find(ctx, search.FindRequest{
			Query: args.Queries[0], More: args.Queries[1:], Paths: list(args.Path), Langs: list(args.Lang),
			Kinds: list(args.Kind), Since: args.Since, Budget: args.Budget,
		})
	case name == toolOpen:
		if len(args.Refs) == 0 {
			return nil, errors.New("open needs refs")
		}
		return eng.Open(ctx, args.Budget, args.Refs...)
	}
	target := args.Path
	if target == "" {
		target = "."
	}
	return eng.Map(ctx, target, args.Budget)
}
