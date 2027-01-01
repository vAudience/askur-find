// SPDX-License-Identifier: AGPL-3.0-only

package index

import (
	"encoding/binary"
	"errors"
	"slices"

	"github.com/vAudience/askur-find/code/parse"
)

var errPacked = errors.New("packed symbols are cut off or malformed")

const packedStrings, packedNumbers = 5, 3

// encodeSymbols packs symbols in line order: per symbol the strings, each with
// its length first, then the line numbers.
func encodeSymbols(symbols []parse.Symbol) []byte {
	symbols = slices.Clone(symbols)
	slices.SortStableFunc(symbols, func(a, b parse.Symbol) int { return a.Start - b.Start })
	var out []byte
	for _, s := range symbols {
		for _, v := range [packedStrings]string{s.Kind, s.Name, s.Recv, s.Signature, s.Doc} {
			out = binary.AppendUvarint(out, uint64(len(v)))
			out = append(out, v...)
		}
		for _, n := range [packedNumbers]int{s.DocStart, s.Start, s.End} {
			out = binary.AppendVarint(out, int64(n))
		}
	}
	return out
}

// decodeSymbols reads what encodeSymbols wrote; it fails, and never panics, on
// anything else that does not add up.
func decodeSymbols(data []byte) ([]parse.Symbol, error) {
	// One copy for all strings of the file; data belongs to the driver.
	all := string(data)
	var out []parse.Symbol
	for at := 0; at < len(data); {
		var s parse.Symbol
		for _, dst := range [packedStrings]*string{&s.Kind, &s.Name, &s.Recv, &s.Signature, &s.Doc} {
			n, used := binary.Uvarint(data[at:])
			if used <= 0 || n > uint64(len(data)-at-used) {
				return nil, errPacked
			}
			at += used
			*dst = all[at : at+int(n)]
			at += int(n)
		}
		for _, dst := range [packedNumbers]*int{&s.DocStart, &s.Start, &s.End} {
			n, used := binary.Varint(data[at:])
			if used <= 0 {
				return nil, errPacked
			}
			at += used
			*dst = int(n)
		}
		out = append(out, s)
	}
	return out, nil
}
