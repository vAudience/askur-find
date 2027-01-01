// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"encoding/binary"
	"unicode"
	"unicode/utf8"
)

const (
	lowBits  = 0x0101010101010101
	highBits = 0x8080808080808080
)

// lower writes the lower case of src into buf, reusing it. ASCII, nearly all of
// any tree, is one comparison a byte; only other characters are decoded.
func lower(buf, src []byte) []byte {
	buf = buf[:0]
	if cap(buf) < len(src) {
		buf = make([]byte, 0, len(src))
	}
	for i := 0; i < len(src); {
		// Eight ASCII bytes at once.
		if len(src)-i >= 8 {
			if x := binary.LittleEndian.Uint64(src[i:]); x&highBits == 0 {
				upper := (x + (0x80-'A')*lowBits) &^ (x + (0x80-'Z'-1)*lowBits) & highBits
				buf = binary.LittleEndian.AppendUint64(buf, x|upper>>2)
				i += 8
				continue
			}
		}
		if c := src[i]; c < utf8.RuneSelf {
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			buf = append(buf, c)
			i++
			continue
		}
		r, n := utf8.DecodeRune(src[i:])
		if low := unicode.ToLower(r); low != r || (r == utf8.RuneError && n == 1) {
			buf = utf8.AppendRune(buf, low)
		} else {
			buf = append(buf, src[i:i+n]...)
		}
		i += n
	}
	return buf
}
