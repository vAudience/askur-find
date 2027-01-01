// SPDX-License-Identifier: AGPL-3.0-only

package parse

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sample = `package x

// Limit is the cap. More text.
const Limit = 10

// Store keeps things.
type Store[K comparable] struct{ m map[K]int }

type Reader interface {
	// Read reads.
	Read(p []byte) (int, error)
}

// Get returns one.
func (s *Store[K]) Get(k K) (int, bool) {
	v, ok := s.m[k]
	return v, ok
}

var a, b = 1, 2
`

func TestGoSymbols(t *testing.T) {
	syms, status := File("go", []byte(sample))
	require.Equal(t, StatusParsed, status)
	got := map[string]Symbol{}
	for _, s := range syms {
		got[s.Name] = s
	}
	assert.Equal(t, "const Limit = 10", got["Limit"].Signature)
	assert.Equal(t, "Limit is the cap.", got["Limit"].Doc)
	assert.Equal(t, 3, got["Limit"].DocStart)
	assert.Equal(t, 4, got["Limit"].Start)
	assert.Equal(t, KindStruct, got["Store"].Kind)
	assert.Equal(t, "type Store[K comparable] struct", got["Store"].Signature)
	assert.Equal(t, KindInterface, got["Reader"].Kind)
	assert.Equal(t, "Reader", got["Read"].Recv)
	assert.Equal(t, "Read(p []byte) (int, error)", got["Read"].Signature)
	assert.Equal(t, "Store", got["Get"].Recv)
	assert.Equal(t, "func (s *Store[K]) Get(k K) (int, bool)", got["Get"].Signature)
	assert.Equal(t, 18, got["Get"].End)
	assert.Contains(t, got, "b")
}

func TestHostileInput(t *testing.T) {
	syms, status := File("go", []byte("package x\nfunc Ok() {}\nfunc ( {{{"))
	assert.Equal(t, StatusPartial, status)
	assert.NotEmpty(t, syms)

	_, status = File("go", []byte("package x\nvar a = "+strings.Repeat("(", 1_000_000)))
	assert.Equal(t, StatusTooDeep, status)

	for _, src := range []string{"", "\x00\x01\x02", strings.Repeat("a.", 500_000), "package x\nvar a = " + strings.Repeat("!", 1_000_000) + "true"} {
		assert.NotPanics(t, func() { File("go", []byte(src)) })
	}
	_, status = File("ruby", []byte("def a; end"))
	assert.Equal(t, StatusNone, status)
}

func names(syms []Symbol) map[string]Symbol {
	out := map[string]Symbol{}
	for _, s := range syms {
		out[qual(s)] = s
	}
	return out
}

func qual(s Symbol) string {
	if s.Recv != "" {
		return s.Recv + "." + s.Name
	}
	return s.Name
}

func TestTypeScriptSymbols(t *testing.T) {
	src := `import x from 'y';

/** Card asks. More. */
export function Card({ a }: Props): JSX.Element {
  return <div>{a}</div>;
}

// Picks one.
export const pick = async (n: number): Promise<number> => {
  return n;
};

export const LIMIT = 3;

export interface Props { a: string }
type Mode = 'a' | 'b';

export class Store<T> {
  get(key: string): T | null {
    return null;
  }
  reset = () => {};
}
`
	syms, status := File(Grammar("x.tsx", "typescript"), []byte(src))
	require.Equal(t, StatusParsed, status)
	got := names(syms)
	assert.Equal(t, KindFunc, got["Card"].Kind)
	assert.Equal(t, "function Card({ a }: Props): JSX.Element", got["Card"].Signature)
	assert.Equal(t, "Card asks.", got["Card"].Doc)
	assert.Equal(t, 3, got["Card"].DocStart)
	assert.Equal(t, 6, got["Card"].End)
	assert.Equal(t, KindFunc, got["pick"].Kind)
	assert.Equal(t, "const pick = async (n: number): Promise<number>", got["pick"].Signature)
	assert.Equal(t, KindConst, got["LIMIT"].Kind)
	assert.Equal(t, KindInterface, got["Props"].Kind)
	assert.Equal(t, KindType, got["Mode"].Kind)
	assert.Equal(t, KindMethod, got["Store.get"].Kind)
	assert.Equal(t, KindMethod, got["Store.reset"].Kind)
}

func TestPythonSymbols(t *testing.T) {
	src := `import os

LIMIT: int = 3


# Guards.
@decorator
def check(a: str, b: int = 0) -> bool:
    """Check a thing. More."""
    return True


class Store(Base):
    """Keeps things."""

    async def get(self, key):
        def inner():
            pass
        return None
`
	syms, status := File("python", []byte(src))
	require.Equal(t, StatusParsed, status)
	got := names(syms)
	assert.Equal(t, KindConst, got["LIMIT"].Kind)
	assert.Equal(t, "def check(a: str, b: int = 0) -> bool", got["check"].Signature)
	assert.Equal(t, "Check a thing.", got["check"].Doc)
	assert.Equal(t, 6, got["check"].DocStart)
	assert.Equal(t, 8, got["check"].Start)
	assert.Equal(t, 10, got["check"].End)
	assert.Equal(t, "class Store(Base)", got["Store"].Signature)
	assert.Equal(t, "async def get(self, key)", got["Store.get"].Signature)
	assert.NotContains(t, got, "inner")
}

// Junk that drives a parser far: it must end, without ending the program.
func TestHostileTrees(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	for _, src := range []string{
		strings.Repeat("a<", 100_000), strings.Repeat("<a>", 50_000), strings.Repeat("`${", 20_000),
		strings.Repeat("x = 1 +\n", 50_000), "\x00\xff\xfe", strings.Repeat("if a:\n ", 20_000),
	} {
		for _, g := range []string{"typescript", "tsx", "python"} {
			assert.NotPanics(t, func() { File(g, []byte(src)) })
		}
	}
}
