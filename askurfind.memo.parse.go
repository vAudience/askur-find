// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"bytes"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Front-matter framing + validation-policy constants.
const (
	frontmatterFence = "---"
	memoFileSuffix   = ".memo.md"
	byteOrderMark    = "\ufeff"

	OnMalformedError = "error"
	OnMalformedWarn  = "warn"
)

// ParsedMemo is the result of parsing one .memo.md file: validated front-matter
// plus the markdown body (front-matter stripped) to be chunked.
type ParsedMemo struct {
	Frontmatter MemoFrontmatter
	Body        string
	Path        string
}

// MemoIssue records why a file was rejected. Ingest collects these and reports
// them; a malformed memo is NEVER silently dropped.
type MemoIssue struct {
	Path   string
	Field  string
	Detail string
}

// ParseMemoFile reads and parses a .memo.md file. It returns either a ParsedMemo
// or a MemoIssue (never both); a hard read error is returned as the error.
func ParseMemoFile(path string) (*ParsedMemo, *MemoIssue, error) {
	raw, err := readRegular(path, noLimit)
	if err != nil {
		return nil, nil, wrapMemoUnreadableError(err, path)
	}
	fm, body, issue := parseMemoBytes(raw, path)
	if issue != nil {
		return nil, issue, nil
	}
	return &ParsedMemo{Frontmatter: *fm, Body: body, Path: path}, nil, nil
}

// parseMemoBytes splits front-matter from body, unmarshals + validates the
// front-matter, and stamps IngestedAt. Pure (no I/O) so it is unit-testable.
func parseMemoBytes(raw []byte, path string) (*MemoFrontmatter, string, *MemoIssue) {
	fmBytes, body, ok := splitFrontmatter(raw)
	if !ok {
		return nil, "", &MemoIssue{Path: path, Field: frontmatterFence, Detail: "missing or unterminated YAML front-matter block"}
	}

	var fm MemoFrontmatter
	if err := yaml.Unmarshal(fmBytes, &fm); err != nil {
		return nil, "", &MemoIssue{Path: path, Field: frontmatterFence, Detail: "invalid YAML: " + err.Error()}
	}

	if fm.IngestedAt.IsZero() {
		fm.IngestedAt = time.Now().UTC()
	}

	if err := memoValidator.Struct(&fm); err != nil {
		return nil, "", &MemoIssue{Path: path, Field: firstValidationField(err), Detail: err.Error()}
	}
	return &fm, body, nil
}

// splitFrontmatter extracts the YAML block delimited by leading `---` fences.
// The file MUST open with a `---` line; the block runs to the next `---` line.
func splitFrontmatter(raw []byte) (frontmatter []byte, body string, ok bool) {
	// Normalize CRLF and strip a leading BOM so fence detection is robust.
	text := strings.TrimPrefix(string(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))), byteOrderMark)
	if !strings.HasPrefix(text, frontmatterFence+"\n") && text != frontmatterFence {
		return nil, "", false
	}
	rest := strings.TrimPrefix(text[len(frontmatterFence):], "\n")
	// Empty front-matter block (closing fence immediately): return an empty block
	// so validation reports the missing required fields (a clearer message than
	// "unterminated").
	if rest == frontmatterFence || strings.HasPrefix(rest, frontmatterFence+"\n") {
		body := strings.TrimPrefix(strings.TrimPrefix(rest, frontmatterFence), "\n")
		return []byte{}, body, true
	}
	end := strings.Index(rest, "\n"+frontmatterFence)
	if end < 0 {
		return nil, "", false
	}
	fmBlock := rest[:end]
	after := strings.TrimPrefix(rest[end+len("\n"+frontmatterFence):], "\n")
	return []byte(fmBlock), after, true
}
