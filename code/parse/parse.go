// SPDX-License-Identifier: AGPL-3.0-only

// Package parse turns source text into symbols. A language without a parser
// yields StatusNone: its files are still searched as text.
package parse

import "strings"

// Symbol kinds.
const (
	KindFunc      = "func"
	KindMethod    = "method"
	KindType      = "type"
	KindStruct    = "struct"
	KindInterface = "interface"
	KindConst     = "const"
	KindVar       = "var"
	KindSection   = "section" // of a note
)

// Parse results.
const (
	StatusParsed  = "parsed"
	StatusPartial = "partial" // syntax errors: what could be read is listed
	StatusTooDeep = "too deeply nested"
	StatusNone    = "no parser"
	StatusTimeout = "parse deadline passed"
	StatusBusy    = "not parsed yet" // other parses did not end; try again later
)

const (
	maxNesting   = 1000
	maxSignature = 200
	maxValueSig  = 120
	maxDoc       = 120
	maxSymbols   = 5000
	maxName      = 200
	// What is read of a signature or a comment before it is clipped: the
	// source of one declaration may be the whole file, many times over.
	maxRaw = 4096
)

// Symbol is one definition. Lines are 1-based and include the doc comment in
// DocStart..End.
type Symbol struct {
	Kind      string
	Name      string
	Recv      string // receiver or owning type of a method
	Signature string
	Doc       string // first sentence of the doc comment
	DocStart  int    // first line of the doc comment (= Start without one)
	Start     int
	End       int
}

// Parsers is the version stamp of the parsers; a change re-parses indexed files.
const Parsers = "go3 md3 ts2 py2"

// Grammar is the language a file is parsed as: TSX has its own grammar.
func Grammar(path, lang string) string {
	if lang == "typescript" && strings.HasSuffix(strings.ToLower(path), ".tsx") {
		return "tsx"
	}
	return lang
}

// File parses src of the given grammar.
func File(lang string, src []byte) ([]Symbol, string) {
	switch lang {
	case "markdown":
		return markdownFile(src)
	case "go", "typescript", "tsx", "python":
	default:
		return nil, StatusNone
	}
	if tooDeep(src) {
		return nil, StatusTooDeep
	}
	leave, ok := parsing.enter(len(src), gatePatience)
	if !ok {
		return nil, StatusBusy
	}
	if lang == "go" {
		defer leave()
		return goFile(src)
	}
	return treeFile(lang, src, leave)
}

// tooDeep bounds the recursion a parser can be driven into.
func tooDeep(src []byte) bool {
	depth := 0
	for _, c := range src {
		switch c {
		case '(', '[', '{':
			if depth++; depth > maxNesting {
				return true
			}
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
	}
	return false
}

// head is at most n bytes of s, cut between characters.
func head[T string | []byte](s T, n int) T {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// Clip collapses whitespace and bounds the length.
func Clip(s string, n int) string {
	s = head(s, max(maxRaw, 4*n))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}
