// SPDX-License-Identifier: AGPL-3.0-only

package parse

// TypeScript, TSX and Python are parsed with tree-sitter grammars translated to
// Go, so no cgo is needed. A running parse cannot be cancelled, so it is bounded
// by the file size limit of the scan, a memory ceiling per parser, the gate
// that bounds all parses of the process, and a deadline after which the parser
// is abandoned (it keeps its place in the gate until it ends).

import (
	"strings"
	"time"

	"github.com/msuozzo/bonsai"
	py "github.com/msuozzo/bonsai/bonsai-python"
	tsx "github.com/msuozzo/bonsai/bonsai-tsx"
	ts "github.com/msuozzo/bonsai/bonsai-typescript"
)

const (
	parserPages = 2048     // 64 KiB each: 128 MB
	idleParsers = 2        // per grammar
	idleBytes   = 32 << 20 // a parser that grew beyond this is not kept
)

// parseDeadline is a variable so that tests on a slow machine can wait longer.
var parseDeadline = 5 * time.Second

type pooled struct {
	p   *bonsai.Parser
	mem *bonsai.Memory
}

type grammar struct {
	idle chan pooled
	make func(*bonsai.Memory) *bonsai.Parser
}

func newGrammar(f func(*bonsai.Memory) *bonsai.Parser) *grammar {
	return &grammar{idle: make(chan pooled, idleParsers), make: f}
}

var grammars = map[string]*grammar{
	"typescript": newGrammar(func(m *bonsai.Memory) *bonsai.Parser {
		m.Grow(ts.InitialPages, 0)
		mod := ts.New(&bonsai.HostEnv{Mem: m})
		return bonsai.NewFromModule(mod, m, mod.Xtree_sitter_typescript())
	}),
	"tsx": newGrammar(func(m *bonsai.Memory) *bonsai.Parser {
		m.Grow(tsx.InitialPages, 0)
		mod := tsx.New(&bonsai.HostEnv{Mem: m})
		return bonsai.NewFromModule(mod, m, mod.Xtree_sitter_tsx())
	}),
	"python": newGrammar(func(m *bonsai.Memory) *bonsai.Parser {
		m.Grow(py.InitialPages, 0)
		mod := py.New(&bonsai.HostEnv{Mem: m})
		return bonsai.NewFromModule(mod, m, mod.Xtree_sitter_python())
	}),
}

type treeSource struct {
	src   []byte
	lines []string
	out   []Symbol

	above struct { // the last answer of commentAbove
		line, from int
		text       string
	}
}

// parse runs a pooled parser and calls read with the tree. A parser that ran
// out of memory, or grew large, is dropped.
func (g *grammar) parse(src []byte, read func(*bonsai.Node)) (status string) {
	status = StatusPartial
	defer func() { _ = recover() }() // out of memory inside a parser is a panic
	var p pooled
	select {
	case p = <-g.idle:
	default:
		p.mem = &bonsai.Memory{Max: parserPages}
		p.p = g.make(p.mem)
	}
	root, _ := p.p.Parse(src)
	if len(p.mem.Buf) <= idleBytes {
		select {
		case g.idle <- p:
		default:
		}
	}
	if root == nil {
		return status
	}
	if !root.HasError() {
		status = StatusParsed
	}
	read(root)
	return status
}

// treeFile parses and lists under one deadline; leave is called when the work
// has ended, however late.
func treeFile(lang string, src []byte, leave func()) ([]Symbol, string) {
	type result struct {
		symbols []Symbol
		status  string
	}
	done := make(chan result, 1)
	go func() {
		defer leave()
		t := &treeSource{src: src}
		status := grammars[lang].parse(src, func(root *bonsai.Node) {
			t.lines = strings.Split(string(src), "\n")
			for _, n := range root.Children {
				if lang == "python" {
					t.python(n, n, "")
				} else {
					t.typescript(n, n)
				}
			}
		})
		done <- result{t.out, status}
	}()
	select {
	case r := <-done:
		return r.symbols, r.status
	case <-time.After(parseDeadline):
		return nil, StatusTimeout
	}
}

// add records a definition. outer is the node that begins it (an export or a
// decorator), node the definition itself.
func (t *treeSource) add(kind, name, recv, signature, doc string, outer, node *bonsai.Node) {
	if name == "" || len(t.out) >= maxSymbols {
		return
	}
	s := Symbol{Kind: kind, Name: head(name, maxName), Recv: head(recv, maxName), Signature: Clip(signature, maxSignature), Doc: doc}
	s.Start = int(node.StartPoint.Row) + 1
	s.DocStart = int(outer.StartPoint.Row) + 1
	s.End = int(outer.EndPoint.Row) + 1
	if from, above := t.commentAbove(s.DocStart); from < s.DocStart {
		s.DocStart = from
		if s.Doc == "" {
			s.Doc = above
		}
	}
	t.out = append(t.out, s)
}

// maxCommentLines bounds how far above a definition its comment is looked for.
const maxCommentLines = 200

// commentAbove finds the comment lines standing directly over line.
func (t *treeSource) commentAbove(line int) (int, string) {
	if line == t.above.line { // many definitions on one line
		return t.above.from, t.above.text
	}
	from, block := line, false
	for from > 1 && line-from < maxCommentLines {
		l := strings.TrimSpace(t.lines[from-2])
		switch {
		case block:
			block = !strings.HasPrefix(l, "/*")
		case strings.HasSuffix(l, "*/"):
			block = !strings.HasPrefix(l, "/*")
		case strings.HasPrefix(l, "//"), strings.HasPrefix(l, "#"):
		default:
			goto done
		}
		from--
	}
done:
	var text []string
	size := 0
	for _, l := range t.lines[from-1 : line-1] {
		if size > maxRaw {
			break
		}
		size += len(l)
		l = head(l, maxRaw)
		if l = strings.TrimSpace(strings.TrimRight(strings.TrimLeft(l, "/*# \t"), "*/ \t")); l != "" {
			text = append(text, l)
		} else if len(text) > 0 {
			break
		}
	}
	t.above.line, t.above.from, t.above.text = line, from, firstSentence(strings.Join(text, " "))
	return from, t.above.text
}

// head is the source from the node's start to its body, without it.
func (t *treeSource) head(node, body *bonsai.Node) string {
	end := node.EndByte
	if body != nil {
		end = body.StartByte
	}
	s := string(head(t.src[node.StartByte:end], maxRaw))
	if body == nil {
		s, _, _ = strings.Cut(s, "\n")
	}
	return strings.TrimRight(strings.TrimSpace(s), "{:= ")
}

func (t *treeSource) name(n *bonsai.Node) string {
	if c := n.ChildByField("name"); c != nil {
		return string(c.Text(t.src))
	}
	return ""
}

func (t *treeSource) typescript(outer, n *bonsai.Node) {
	body := n.ChildByField("body")
	switch n.Kind {
	case "export_statement", "ambient_declaration":
		for _, c := range n.Children {
			if c.Named {
				t.typescript(outer, c)
			}
		}
	case "function_declaration", "generator_function_declaration", "function_signature":
		t.add(KindFunc, t.name(n), "", t.head(n, body), "", outer, n)
	case "class_declaration", "abstract_class_declaration":
		name := t.name(n)
		t.add(KindType, name, "", t.head(n, body), "", outer, n)
		if body != nil {
			t.members(name, body)
		}
	case "interface_declaration":
		t.add(KindInterface, t.name(n), "", t.head(n, body), "", outer, n)
	case "enum_declaration", "type_alias_declaration":
		t.add(KindType, t.name(n), "", t.head(n, body), "", outer, n)
	case "internal_module", "module":
		if body != nil {
			for _, c := range body.Children {
				if c.Named && c.Kind != "internal_module" {
					t.typescript(c, c)
				}
			}
		}
	case "lexical_declaration", "variable_declaration":
		for _, d := range n.Children {
			if d.Kind != "variable_declarator" {
				continue
			}
			kind, sig := KindConst, t.head(outer, nil)
			if v := d.ChildByField("value"); v != nil {
				switch v.Kind {
				case "arrow_function", "function_expression", "function":
					kind, sig = KindFunc, t.head(n, v.ChildByField("body"))
				}
			}
			t.add(kind, t.name(d), "", strings.TrimSuffix(sig, " =>"), "", outer, n)
		}
	}
}

func (t *treeSource) members(class string, body *bonsai.Node) {
	for _, m := range body.Children {
		switch m.Kind {
		case "method_definition", "method_signature", "abstract_method_signature":
			t.add(KindMethod, t.name(m), class, t.head(m, m.ChildByField("body")), "", m, m)
		case "public_field_definition":
			if v := m.ChildByField("value"); v != nil && v.Kind == "arrow_function" {
				t.add(KindMethod, t.name(m), class, t.head(m, v.ChildByField("body")), "", m, m)
			}
		}
	}
}

func (t *treeSource) python(outer, n *bonsai.Node, class string) {
	body := n.ChildByField("body")
	switch n.Kind {
	case "decorated_definition":
		if d := n.ChildByField("definition"); d != nil {
			t.python(outer, d, class)
		}
	case "function_definition":
		kind := KindFunc
		if class != "" {
			kind = KindMethod
		}
		t.add(kind, t.name(n), class, t.head(n, body), t.docstring(body), outer, n)
	case "class_definition":
		name := t.name(n)
		t.add(KindType, name, class, t.head(n, body), t.docstring(body), outer, n)
		if body != nil && class == "" {
			for _, c := range body.Children {
				t.python(c, c, name)
			}
		}
	case "expression_statement":
		// Module constants: NAME = … and NAME: Type = …
		if class != "" {
			return
		}
		for _, c := range n.Children {
			if c.Kind != "assignment" {
				continue
			}
			if left := c.ChildByField("left"); left != nil && left.Kind == "identifier" {
				line, _, _ := strings.Cut(string(head(c.Text(t.src), maxRaw)), "\n")
				t.add(KindConst, string(left.Text(t.src)), "", line, "", outer, c)
			}
		}
	case "if_statement", "try_statement":
		// Definitions guarded at module level.
		for _, c := range n.Children {
			if c.Kind == "block" {
				for _, d := range c.Children {
					if d.Kind != "if_statement" && d.Kind != "try_statement" {
						t.python(d, d, class)
					}
				}
			}
		}
	}
}

func (t *treeSource) docstring(body *bonsai.Node) string {
	if body == nil || len(body.Children) == 0 {
		return ""
	}
	first := body.Children[0]
	if first.Kind == "expression_statement" && len(first.Children) > 0 {
		first = first.Children[0]
	}
	if first.Kind != "string" {
		return ""
	}
	return firstSentence(strings.Trim(string(head(first.Text(t.src), maxRaw)), "rRbBuUfF\"' \n\t"))
}
