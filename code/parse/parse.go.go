// SPDX-License-Identifier: AGPL-3.0-only

package parse

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
)

func goFile(src []byte) (symbols []Symbol, status string) {
	// A parser bug on a hostile file must not end the program.
	defer func() {
		if recover() != nil {
			symbols, status = nil, StatusPartial
		}
	}()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, parser.ParseComments|parser.SkipObjectResolution)
	status = StatusParsed
	if err != nil {
		status = StatusPartial
	}
	if file == nil {
		return nil, status
	}
	g := &goSource{src: src, fset: fset}
	for _, decl := range file.Decls {
		if len(g.out) >= maxSymbols {
			break
		}
		switch d := decl.(type) {
		case *ast.FuncDecl:
			g.function(d)
		case *ast.GenDecl:
			g.general(d)
		}
	}
	return g.out, status
}

type goSource struct {
	src  []byte
	fset *token.FileSet
	out  []Symbol

	doc  *ast.CommentGroup // the last one read, and its first sentence
	said string
}

// at is the place in the file itself: a //line comment, which generators write
// and anyone can, must not move it.
func (g *goSource) at(p token.Pos) token.Position { return g.fset.PositionFor(p, false) }

func (g *goSource) text(from, to token.Pos) string {
	a, b := g.at(from).Offset, g.at(to).Offset
	if a < 0 || b > len(g.src) || a > b {
		return ""
	}
	return string(head(g.src[a:b], maxRaw))
}

func (g *goSource) add(s Symbol, node ast.Node, doc *ast.CommentGroup) {
	s.Start = g.at(node.Pos()).Line
	s.End = g.at(node.End()).Line
	s.DocStart = s.Start
	if doc != nil {
		s.DocStart = g.at(doc.Pos()).Line
		// One comment may stand over very many names.
		if doc != g.doc {
			g.doc, g.said = doc, firstSentence(doc.Text())
		}
		s.Doc = g.said
	}
	if s.Name != "" && s.Name != "_" && len(g.out) < maxSymbols {
		s.Name, s.Recv = head(s.Name, maxName), head(s.Recv, maxName)
		g.out = append(g.out, s)
	}
}

func firstSentence(doc string) string {
	para, _, _ := strings.Cut(head(doc, maxRaw), "\n\n")
	para = strings.Join(strings.Fields(para), " ")
	if i := strings.Index(para, ". "); i > 0 {
		para = para[:i+1]
	}
	return Clip(para, maxDoc)
}

func (g *goSource) function(d *ast.FuncDecl) {
	s := Symbol{Kind: KindFunc, Name: d.Name.Name}
	if d.Recv != nil && len(d.Recv.List) > 0 {
		s.Kind, s.Recv = KindMethod, typeName(d.Recv.List[0].Type)
	}
	end := d.End()
	if d.Body != nil {
		end = d.Body.Lbrace
	}
	s.Signature = Clip(g.text(d.Pos(), end), maxSignature)
	g.add(s, d, d.Doc)
}

// typeName is the bare name of a receiver type: *T[K] -> T.
func typeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return typeName(t.X)
	case *ast.IndexExpr:
		return typeName(t.X)
	case *ast.IndexListExpr:
		return typeName(t.X)
	case *ast.Ident:
		return t.Name
	}
	return ""
}

func (g *goSource) general(d *ast.GenDecl) {
	for _, spec := range d.Specs {
		// A spec standing alone carries the declaration's doc and keyword line.
		var node ast.Node = spec
		if !d.Lparen.IsValid() {
			node = d
		}
		switch sp := spec.(type) {
		case *ast.TypeSpec:
			g.typeSpec(sp, node, pick(sp.Doc, d, node))
		case *ast.ValueSpec:
			kind := KindVar
			if d.Tok == token.CONST {
				kind = KindConst
			}
			line, _, _ := strings.Cut(g.text(sp.Pos(), sp.End()), "\n")
			signature := Clip(kind+" "+line, maxValueSig)
			for _, n := range sp.Names {
				if len(g.out) >= maxSymbols {
					break
				}
				g.add(Symbol{Kind: kind, Name: n.Name, Signature: signature}, node, pick(sp.Doc, d, node))
			}
		}
	}
}

func pick(own *ast.CommentGroup, d *ast.GenDecl, node ast.Node) *ast.CommentGroup {
	if own == nil && node == ast.Node(d) {
		return d.Doc
	}
	return own
}

func (g *goSource) typeSpec(sp *ast.TypeSpec, node ast.Node, doc *ast.CommentGroup) {
	name := sp.Name.Name
	s := Symbol{Kind: KindType, Name: name}
	head := "type " + g.text(sp.Pos(), sp.Type.Pos())
	switch t := sp.Type.(type) {
	case *ast.StructType:
		s.Kind, s.Signature = KindStruct, Clip(head+"struct", maxSignature)
	case *ast.InterfaceType:
		s.Kind, s.Signature = KindInterface, Clip(head+"interface", maxSignature)
		g.add(s, node, doc)
		for _, m := range t.Methods.List {
			if ft, ok := m.Type.(*ast.FuncType); ok && len(m.Names) == 1 {
				sig := m.Names[0].Name + strings.TrimPrefix(g.text(ft.Pos(), ft.End()), "func")
				g.add(Symbol{Kind: KindMethod, Name: m.Names[0].Name, Recv: name, Signature: Clip(sig, maxSignature)}, m, m.Doc)
			}
		}
		return
	default:
		s.Signature = Clip("type "+g.text(sp.Pos(), sp.End()), maxSignature)
	}
	g.add(s, node, doc)
}
