// SPDX-License-Identifier: AGPL-3.0-only

package search

// Names come from the searched tree, and an agent reads the answer as the word
// of the tool. So a name never enters a suggested command unless a shell takes
// it literally, and an odd path is shown in quotes, where it cannot pass for a
// line of the tool's own.

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/vAudience/askur-find/internal/visible"
)

var safeRe = regexp.MustCompile(`^[\p{L}\p{N}_./@][\p{L}\p{N}_./@+,-]*$`)

func safe(s string) bool {
	return len(s) <= maxLineChars && safeRe.MatchString(s) && !visible.HasHidden(s)
}

// shown is a path as it stands in an answer.
func shown(p string) string {
	if safe(p) {
		return p
	}
	return clean(visible.Quote(p))
}

// maxNestedNamed bounds the nested repositories named in one answer.
const maxNestedNamed = 5

// nestedNotes says which repositories inside the root were not searched, and
// how to search them: each is a root of its own.
func (e *Engine) nestedNotes(a *Answer) {
	var full, empty []string
	for _, n := range e.state.Nested {
		if n.CheckedIn {
			full = append(full, shown(filepath.Join(e.repo.Root, filepath.FromSlash(n.Path))))
		} else {
			empty = append(empty, shown(n.Path))
		}
	}
	list := func(names []string) string {
		s := strings.Join(names[:min(len(names), maxNestedNamed)], " ")
		if rest := len(names) - maxNestedNamed; rest > 0 {
			s += " and " + strconv.Itoa(rest) + " more"
		}
		return s
	}
	if len(full) > 0 {
		a.Notes = append(a.Notes, "not searched, "+strconv.Itoa(len(full))+" nested repositories or submodules: "+list(full)+
			" (search one with --repo DIR; askur-find mcp takes --repo at start)")
	}
	if len(empty) > 0 {
		a.Notes = append(a.Notes, "not searched, "+strconv.Itoa(len(empty))+" submodules not checked out: "+list(empty))
	}
}

// SuggestRepo makes the commands an answer names carry --repo dir: without it
// they would search whatever stands around the caller.
func (e *Engine) SuggestRepo(dir string) { e.repoFlag = " --repo " + argument(dir) }

// argument is s as one word of a shell. What cannot be printed cannot be typed:
// a placeholder stands for it.
func argument(s string) string {
	if safe(s) {
		return s
	}
	if visible.HasHidden(s) {
		return "DIR"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// command is the start of a command an answer names.
func command(name, repoFlag string) string { return "askur-find " + name + repoFlag + " " }

// suggest is a next step naming something from the tree, or nothing when the
// name cannot be typed as it is.
func (a *Answer) suggest(cmd, name, comment string) string {
	if !safe(name) {
		return ""
	}
	return command(cmd, a.repoFlag) + name + comment
}
