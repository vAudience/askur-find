// SPDX-License-Identifier: AGPL-3.0-only

package repo

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ignoreRule is one line of an ignore file, anchored at the directory that
// holds the file.
type ignoreRule struct {
	base    string // directory of the ignore file, "" = the top of all paths
	re      *regexp.Regexp
	negate  bool
	dirOnly bool
}

type ignoreSet []ignoreRule

// Every rule is tried on every path: what a tree may ask of that is bounded.
const (
	maxIgnoreRules = 2000
	maxIgnoreLine  = 300
	maxIgnoreStars = 8
	// The limits above do not bound the time: thousands of rules that each
	// look at a whole name, over very many names. So the time is bounded too.
	// Going on without the rules would search what they exclude: the call ends.
	maxIgnoreTime = 15 * time.Second
)

var errIgnoreCostly = errors.New("the ignore files of this tree take too long to apply (rules built to be slow?)")

// ignorer applies the rules of one scan and counts what that costs.
type ignorer struct {
	ignoreSet
	spent, most time.Duration

	// Rules may stand above the root. So paths are matched from the top of the
	// file system: prefix is the root as such a path, with a "/" at its end.
	prefix string
	all    bool // the root itself is excluded, and with it everything

	dropped int    // rules of other tools' files that were not applied
	first   string // where the first of them stands
}

func newIgnorer() *ignorer { return &ignorer{most: maxIgnoreTime} }

func (g *ignorer) ignored(match func() bool) (bool, error) {
	if g.all {
		return true, nil
	}
	if len(g.ignoreSet) == 0 {
		return false, nil
	}
	start := time.Now()
	out := match()
	if g.spent += time.Since(start); g.spent > g.most {
		return false, errIgnoreCostly
	}
	return out, nil
}

// ruleError is a line of an ignore file that cannot be applied.
type ruleError struct {
	line int
	why  string
}

// add parses gitignore-style text found in directory base. What it cannot
// apply it returns: to leave a rule out without a word would show what the
// rule was written to keep out.
func (s *ignoreSet) add(base string, content []byte) []ruleError {
	var bad []ruleError
	text := strings.TrimPrefix(string(content), "\ufeff") // as git does
	for i, line := range strings.Split(text, "\n") {
		line = trimBlanks(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r, why := parseRule(line)
		if why == "" && len(*s) >= maxIgnoreRules {
			why = "more than " + strconv.Itoa(maxIgnoreRules) + " rules"
		}
		if why != "" {
			bad = append(bad, ruleError{i + 1, why})
			continue
		}
		r.base = base
		*s = append(*s, r)
	}
	return bad
}

// trimBlanks cuts blanks at the end, but not one behind a backslash.
func trimBlanks(s string) string {
	for s != "" && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		rest := s[:len(s)-1]
		if slashes := len(rest) - len(strings.TrimRight(rest, `\`)); slashes%2 == 1 {
			break
		}
		s = rest
	}
	return s
}

// parseRule reads one rule, or says why it cannot.
func parseRule(line string) (ignoreRule, string) {
	var r ignoreRule
	if len(line) > maxIgnoreLine {
		return r, "longer than " + strconv.Itoa(maxIgnoreLine) + " bytes"
	}
	if strings.HasPrefix(line, "!") {
		r.negate, line = true, line[1:]
	}
	if strings.HasSuffix(line, "/") {
		r.dirOnly, line = true, strings.TrimSuffix(line, "/")
	}
	anchored := strings.Contains(line, "/")
	line = strings.TrimPrefix(line, "/")
	if line == "" {
		return r, "names nothing"
	}
	expr, why := globToRegexp(line)
	if why != "" {
		return r, why
	}
	if !anchored {
		expr = "(?:.*/)?" + expr
	}
	// (?s): a name may hold a line break.
	re, err := regexp.Compile("(?s)^" + expr + "$")
	if err != nil {
		return r, "not a pattern"
	}
	r.re = re
	return r, ""
}

// globToRegexp translates a gitignore glob the way git reads it: "**" crosses
// directories only where it stands alone between slashes, and neither "?" nor a
// class matches a slash.
func globToRegexp(glob string) (expr, why string) {
	var b strings.Builder
	stars := 0
	for i := 0; i < len(glob); {
		c := glob[i]
		switch c {
		case '*':
			from := i
			for i < len(glob) && glob[i] == '*' {
				i++
			}
			if stars++; stars > maxIgnoreStars {
				return "", "more than " + strconv.Itoa(maxIgnoreStars) + " wildcards *"
			}
			alone := i-from > 1 && (from == 0 || glob[from-1] == '/') && (i == len(glob) || glob[i] == '/')
			switch {
			case !alone:
				b.WriteString("[^/]*")
			case i == len(glob):
				b.WriteString(".*")
			default:
				b.WriteString("(?:.*/)?")
				i++ // the slash is part of it
			}
		case '?':
			b.WriteString("[^/]")
			i++
		case '[':
			class, n, why := globClass(glob[i:])
			if why != "" {
				return "", why
			}
			b.WriteString(class)
			i += n
		case '\\':
			if i++; i == len(glob) {
				return "", `ends in a single \`
			}
			fallthrough
		default:
			_, n := utf8.DecodeRuneInString(glob[i:])
			b.WriteString(regexp.QuoteMeta(glob[i : i+n]))
			i += n
		}
	}
	return b.String(), ""
}

// posixClasses are the names that may stand in a class as [:name:]; they mean
// ASCII, as in git.
var posixClasses = map[string]string{
	"alnum": "09AZaz", "alpha": "AZaz", "blank": "\t\t  ", "cntrl": "\x00\x1f\x7f\x7f", "digit": "09", "graph": "!~",
	"lower": "az", "print": " ~", "punct": "!/:@[`{~", "space": "\t\r  ", "upper": "AZ", "xdigit": "09AFaf",
}

// globClass translates the class at the start of glob, "[" included, and says
// how long it is. The members are written anew as numbers, so that none of them
// means something else to the regexp package.
func globClass(glob string) (expr string, n int, why string) {
	const open = "a [ without its ]"
	i := 1
	negate := i < len(glob) && (glob[i] == '!' || glob[i] == '^')
	if negate {
		i++
	}
	var ranges [][2]rune
	// one reads a member; a backslash takes away its meaning.
	one := func() (rune, bool) {
		if i < len(glob) && glob[i] == '\\' {
			i++
		}
		if i >= len(glob) {
			return 0, false
		}
		r, size := utf8.DecodeRuneInString(glob[i:])
		i += size
		return r, true
	}
	for first := true; ; first = false {
		if i >= len(glob) {
			return "", 0, open
		}
		if glob[i] == ']' && !first {
			i++
			break
		}
		if strings.HasPrefix(glob[i:], "[:") {
			name, _, ok := strings.Cut(glob[i+2:], ":]")
			pairs, known := posixClasses[name]
			if !ok || !known {
				return "", 0, "an unknown class [: :]"
			}
			for p := 0; p < len(pairs); p += 2 {
				ranges = append(ranges, [2]rune{rune(pairs[p]), rune(pairs[p+1])})
			}
			i += len("[::]") + len(name)
			continue
		}
		lo, ok := one()
		if !ok {
			return "", 0, open
		}
		hi := lo
		if i+1 < len(glob) && glob[i] == '-' && glob[i+1] != ']' {
			i++
			if hi, ok = one(); !ok {
				return "", 0, open
			}
		}
		if hi < lo {
			return "", 0, "a range that runs backwards"
		}
		ranges = append(ranges, [2]rune{lo, hi})
	}
	var b strings.Builder
	write := func(lo, hi rune) {
		if lo <= hi {
			fmt.Fprintf(&b, `\x{%x}-\x{%x}`, lo, hi)
		}
	}
	for _, r := range ranges {
		if !negate && r[0] <= '/' && '/' <= r[1] {
			write(r[0], '/'-1)
			write('/'+1, r[1])
			continue
		}
		write(r[0], r[1])
	}
	switch {
	case negate:
		return "[^/" + b.String() + "]", i, ""
	case b.Len() == 0:
		return "", 0, "a class that matches nothing"
	}
	return "[" + b.String() + "]", i, ""
}

// match reports whether rel (slash path from the top) is ignored.
func (s ignoreSet) match(rel string, isDir bool) bool {
	ignored := false
	for _, r := range s {
		if r.dirOnly && !isDir {
			continue
		}
		sub := rel
		if r.base != "" {
			if !strings.HasPrefix(rel, r.base+"/") {
				continue
			}
			sub = rel[len(r.base)+1:]
		}
		if r.re.MatchString(sub) {
			ignored = !r.negate
		}
	}
	return ignored
}

// matchPath checks a file of the root and every directory above it.
func (g *ignorer) matchPath(rel string) bool { return g.matchEntry(rel, false) }

// matchDir checks a directory of the root and every directory above it.
func (g *ignorer) matchDir(rel string) bool { return g.matchEntry(rel, true) }

// matchOne checks rel alone.
func (g *ignorer) matchOne(rel string, isDir bool) bool { return g.match(g.prefix+rel, isDir) }

func (g *ignorer) matchEntry(rel string, isDir bool) bool {
	for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
		if g.matchOne(dir, true) {
			return true
		}
	}
	return g.matchOne(rel, isDir)
}
