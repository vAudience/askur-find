// SPDX-License-Identifier: AGPL-3.0-only

// Package visible makes text of unknown origin safe to show: nothing in it steers
// a terminal, and nothing in it is invisible to a person while a model reads it.
package visible

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Hidden says whether r is a control character or has no shape of its own.
// Other_Default_Ignorable_Code_Point holds letters too, such as the Hangul
// fillers, so that asking for letters does not exclude it.
func Hidden(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Cf, unicode.Zl, unicode.Zp,
		unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// HasHidden says whether s holds a hidden character or is not valid UTF-8.
func HasHidden(s string) bool { return !utf8.ValidString(s) || strings.ContainsFunc(s, Hidden) }

// Line is s without hidden characters, as one line. Tabs stay.
func Line(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\t' && Hidden(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}

// Text is Line for text of several lines: a line break stays one.
func Text(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = Line(l)
	}
	return strings.Join(lines, "\n")
}

// Words is s as one line in which a break is a space, so that words do not run
// together.
func Words(s string) string {
	return Line(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, s))
}

// Quote is strconv.Quote with every hidden character written as an escape.
func Quote(s string) string {
	return escape(strconv.Quote(s), func(r rune) string { return fmt.Sprintf(`\U%08x`, r) })
}

// Name is a file name as it can be shown: as it is, or quoted when something in
// it is hidden.
func Name(s string) string {
	if HasHidden(s) {
		return Quote(s)
	}
	return s
}

// escape writes hidden characters as \uXXXX, those beyond 16 bits as beyond says.
// A line break stays: in quoted text and in JSON it is not part of a value.
func escape(s string, beyond func(rune) string) string {
	if !strings.ContainsFunc(s, Hidden) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case !Hidden(r) || r == '\n':
			b.WriteRune(r)
		case r <= 0xFFFF:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteString(beyond(r))
		}
	}
	return b.String()
}

// WriteJSON writes v as one line of JSON. Hidden characters are escaped and not
// removed: whoever decodes it gets the value as it is, for example a path that
// can be opened, and whoever reads the raw text sees them.
func WriteJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := io.WriteString(w, escape(buf.String(), func(r rune) string {
		hi, lo := utf16.EncodeRune(r)
		return fmt.Sprintf(`\u%04x\u%04x`, hi, lo)
	}))
	return err
}
