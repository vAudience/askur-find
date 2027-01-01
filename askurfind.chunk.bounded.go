// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// splitBounded splits text into segments each at most maxChars runes long,
// preferring natural boundaries via a fallback cascade
// (paragraph → line → sentence → word → hard cut). Consecutive segments overlap
// by overlapChars runes (the NEXT segment starts overlapChars before the split),
// which never grows a segment past maxChars — length is always end-start ≤ max.
func splitBounded(text string, maxChars, overlapChars int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	r := []rune(text)
	if len(r) <= maxChars {
		return []string{text}
	}
	var out []string
	start := 0
	for start < len(r) {
		end := start + maxChars
		if end >= len(r) {
			out = appendNonEmpty(out, string(r[start:]))
			break
		}
		split := bestBoundary(r, start, end)
		out = appendNonEmpty(out, string(r[start:split]))
		next := split - overlapChars
		if next <= start {
			next = split // guarantee forward progress even with large overlap
		}
		start = next
	}
	return out
}

// bestBoundary returns a rune index in (start, end] at which to split, trying
// separators from strongest (paragraph break) to weakest (hard cut).
func bestBoundary(r []rune, start, end int) int {
	for i := end - 1; i > start; i-- { // paragraph break
		if r[i] == '\n' && r[i-1] == '\n' {
			return i + 1
		}
	}
	for i := end - 1; i > start; i-- { // any line break
		if r[i] == '\n' {
			return i + 1
		}
	}
	for i := end - 1; i > start; i-- { // sentence end followed by space
		if r[i] == ' ' && (r[i-1] == '.' || r[i-1] == '!' || r[i-1] == '?') {
			return i + 1
		}
	}
	for i := end - 1; i > start; i-- { // word boundary
		if r[i] == ' ' {
			return i + 1
		}
	}
	return end // no boundary found — hard cut at max
}

// fuseSmall merges any chunk shorter than minChars into its predecessor when the
// combined length stays within maxChars, reducing fragment noise. HeadingPath of
// the predecessor is kept; Seq is reassigned by the caller after fusion.
func fuseSmall(chunks []Chunk, minChars, maxChars int) []Chunk {
	if len(chunks) == 0 {
		return chunks
	}
	out := make([]Chunk, 0, len(chunks))
	for _, c := range chunks {
		if len(out) > 0 && runeLen(c.Text) < minChars {
			prev := &out[len(out)-1]
			if runeLen(prev.Text)+runeLen(c.Text) <= maxChars {
				prev.Text = prev.Text + "\n\n" + c.Text
				prev.ContentHash = contentHash(prev.Text)
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

func appendNonEmpty(out []string, s string) []string {
	if trimmed := strings.TrimSpace(s); trimmed != "" {
		return append(out, trimmed)
	}
	return out
}

func runeLen(s string) int { return len([]rune(s)) }

// contentHash is the sha256 hex of chunk text — the incremental-re-embed anchor
// and a dedup signal.
func contentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
