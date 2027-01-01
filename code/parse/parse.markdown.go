// SPDX-License-Identifier: AGPL-3.0-only

package parse

import (
	"regexp"
	"strings"
)

var headingRe = regexp.MustCompile(`^(#{1,6})[ \t]+(.*?)[ \t#]*$`)

const preamble = "(start)"

// markdownFile makes every section of a note a symbol: from its heading to the
// next one, named by the heading, its signature the path of headings. Headings
// inside fenced code are text.
func markdownFile(src []byte) ([]Symbol, string) {
	lines := strings.Split(strings.TrimSuffix(string(src), "\n"), "\n")
	var out []Symbol
	var path [6]string
	fence := ""
	name, sig, start := preamble, preamble, 1
	cut := func(end int) {
		if end >= start && len(out) < maxSymbols && strings.TrimSpace(strings.Join(lines[start-1:end], "")) != "" {
			out = append(out, Symbol{Kind: KindSection, Name: name, Signature: Clip("§ "+sig, maxSignature), DocStart: start, Start: start, End: end})
		}
	}
	for i, l := range lines {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			switch {
			case fence == "":
				fence = t[:3]
			case strings.HasPrefix(t, fence):
				fence = ""
			}
			continue
		}
		m := headingRe.FindStringSubmatch(strings.TrimSuffix(l, "\r"))
		if m == nil || fence != "" {
			continue
		}
		cut(i)
		level := len(m[1])
		heading := Clip(m[2], maxSignature) // repeated in every path below it
		path[level-1] = heading
		clear(path[level:])
		var parts []string
		for _, p := range path[:level] {
			if p != "" {
				parts = append(parts, p)
			}
		}
		name, sig, start = heading, strings.Join(parts, " › "), i+1
	}
	cut(len(lines))
	return out, StatusParsed
}
