// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// maxHeadingLevel is the deepest markdown heading level (H6).
const maxHeadingLevel = 6

// markdownParser is constructed once; goldmark parsers are safe for reuse.
var markdownParser = goldmark.New()

// section is a contiguous span of the memo body under a heading path.
type section struct {
	path []string
	text string
}

// ChunkMemo splits a parsed memo's body into chunks by markdown heading structure
// (semantic sections) then bounded char-splitting within each section. Every
// chunk carries its HeadingPath (provenance) and the parent front-matter
// (denormalized for filtering). Heading detection uses the goldmark AST, so a
// '#' inside a fenced code block is NOT treated as a heading.
func ChunkMemo(parsed *ParsedMemo, cfg ChunkingConfig) []Chunk {
	sections := extractSections(parsed.Body, cfg.HeadingLevels)
	var chunks []Chunk
	for _, sec := range sections {
		for _, part := range splitBounded(sec.text, cfg.MaxChunkChars, cfg.OverlapChars) {
			chunks = append(chunks, Chunk{
				ID:          NewChunkID(),
				MemoID:      parsed.Frontmatter.ID,
				HeadingPath: sec.path,
				Text:        part,
				ContentHash: contentHash(part),
				Frontmatter: parsed.Frontmatter,
			})
		}
	}
	chunks = fuseSmall(chunks, cfg.MinChunkChars, cfg.MaxChunkChars)
	for i := range chunks {
		chunks[i].Seq = i
	}
	return chunks
}

// heading is a heading discovered in document order.
type heading struct {
	level     int
	lineStart int // byte offset of the heading's line start in the source
	textValue string
}

// extractSections partitions the body into sections at headings whose level is
// <= headingLevels. Deeper headings stay inside their parent section's text.
// Content before the first qualifying heading forms a path-less preamble section.
// The partition is lossless — every body byte lands in exactly one section.
func extractSections(body string, headingLevels int) []section {
	src := []byte(body)
	if len(bytes.TrimSpace(src)) == 0 {
		return nil
	}
	headings := collectHeadings(src, headingLevels)
	if len(headings) == 0 {
		return []section{{path: nil, text: string(src)}}
	}

	var sections []section
	// Preamble before the first heading.
	if headings[0].lineStart > 0 {
		if pre := strings.TrimSpace(string(src[:headings[0].lineStart])); pre != "" {
			sections = append(sections, section{path: nil, text: pre})
		}
	}
	var stack [maxHeadingLevel + 1]string
	for i, h := range headings {
		for l := h.level + 1; l <= maxHeadingLevel; l++ {
			stack[l] = ""
		}
		stack[h.level] = h.textValue
		end := len(src)
		if i+1 < len(headings) {
			end = headings[i+1].lineStart
		}
		text := strings.TrimSpace(string(src[h.lineStart:end]))
		if text != "" {
			sections = append(sections, section{path: pathFromStack(stack, h.level), text: text})
		}
	}
	return sections
}

// collectHeadings walks the AST and returns qualifying headings in document order.
func collectHeadings(src []byte, headingLevels int) []heading {
	doc := markdownParser.Parser().Parse(text.NewReader(src))
	var headings []heading
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		h, ok := n.(*ast.Heading)
		if !ok || h.Level > headingLevels || h.Lines().Len() == 0 {
			return ast.WalkContinue, nil
		}
		seg := h.Lines().At(0)
		headings = append(headings, heading{
			level:     h.Level,
			lineStart: lineStartOffset(src, seg.Start),
			textValue: headingText(h, src),
		})
		return ast.WalkContinue, nil
	})
	return headings
}

// pathFromStack builds the heading path from the non-empty ancestor entries up to
// and including the current level, tolerating level jumps (e.g. H1 → H3).
func pathFromStack(stack [maxHeadingLevel + 1]string, level int) []string {
	var path []string
	for l := 1; l <= level; l++ {
		if stack[l] != "" {
			path = append(path, stack[l])
		}
	}
	return path
}

// headingText concatenates the heading's line segments (marker already stripped
// by goldmark) into trimmed plain text.
func headingText(n ast.Node, src []byte) string {
	var b strings.Builder
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		b.Write(seg.Value(src))
	}
	return strings.TrimSpace(b.String())
}

// lineStartOffset returns the byte offset of the start of the line containing off.
func lineStartOffset(src []byte, off int) int {
	if off <= 0 || off > len(src) {
		if off > len(src) {
			off = len(src)
		} else {
			return 0
		}
	}
	if i := bytes.LastIndexByte(src[:off], '\n'); i >= 0 {
		return i + 1
	}
	return 0
}
