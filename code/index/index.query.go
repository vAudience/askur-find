// SPDX-License-Identifier: AGPL-3.0-only

package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/vAudience/askur-find/code/parse"
)

// A tree can hold the same definitions under any number of paths at no cost to
// whoever wrote it, so what one call holds of them is bounded.
const (
	maxListed = 600_000 // definitions of one listing (Go's own source: 300,000)
	MaxNamed  = 20_000  // definitions of one name
)

// Def is a symbol at a path of this root.
type Def struct {
	Path, Hash, Lang string
	parse.Symbol
}

const defColumns = `f.path, f.hash, f.lang, s.kind, s.name, s.recv, s.signature, s.doc, s.docstart, s.start, s.end
	FROM symbols s JOIN files f ON f.hash = s.hash AND f.lang = s.lang AND f.root = ? AND f.skip = ''`

func (ix *Index) defs(ctx context.Context, query string, args ...any) ([]Def, error) {
	rows, err := ix.db.QueryContext(ctx, query, append([]any{ix.root}, args...)...)
	if err != nil {
		return nil, wrap(err, "query")
	}
	defer func() { _ = rows.Close() }()
	var out []Def
	for rows.Next() {
		var d Def
		if err := rows.Scan(&d.Path, &d.Hash, &d.Lang, &d.Kind, &d.Name, &d.Recv, &d.Signature, &d.Doc, &d.DocStart, &d.Start, &d.End); err != nil {
			return nil, wrap(err, "query")
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Named returns the symbols whose name equals name, ignoring case.
func (ix *Index) Named(ctx context.Context, name string) ([]Def, error) {
	return ix.defs(ctx, `SELECT `+defColumns+` WHERE s.lname = ? ORDER BY f.path, s.start LIMIT ?`, strings.ToLower(name), MaxNamed)
}

// Symbols returns the definitions of one file in line order.
func (ix *Index) Symbols(ctx context.Context, path string) ([]Def, error) {
	defs, _, err := ix.listed(ctx, nil, ` AND f.path = ?`, path)
	return defs, err
}

// All returns the symbols of the files keep admits (nil: all), by path and line;
// cut when there are more than one call holds.
func (ix *Index) All(ctx context.Context, keep func(path string) bool) ([]Def, bool, error) {
	return ix.listed(ctx, keep, ``)
}

// Under returns the symbols of the files directly in the directory prefix ("" =
// the root, else ending in "/").
func (ix *Index) Under(ctx context.Context, prefix string) ([]Def, bool, error) {
	return ix.listed(ctx, nil, ` AND substr(f.path, 1, length(?)) = ? AND instr(substr(f.path, length(?) + 1), '/') = 0`,
		prefix, prefix, prefix)
}

// listed reads symbols file by file from their packed form.
func (ix *Index) listed(ctx context.Context, keep func(string) bool, where string, args ...any) ([]Def, bool, error) {
	rows, err := ix.db.QueryContext(ctx, `SELECT f.path, f.hash, f.lang, b.data
		FROM files f JOIN blobs b ON b.hash = f.hash AND b.lang = f.lang
		WHERE f.root = ? AND f.skip = ''`+where+` ORDER BY f.path`, append([]any{ix.root}, args...)...)
	if err != nil {
		return nil, false, wrap(err, "query")
	}
	defer func() { _ = rows.Close() }()
	var out []Def
	for rows.Next() {
		var d Def
		var data sql.RawBytes
		if err := rows.Scan(&d.Path, &d.Hash, &d.Lang, &data); err != nil {
			return nil, false, wrap(err, "query")
		}
		if keep != nil && !keep(d.Path) {
			continue
		}
		symbols, err := decodeSymbols(data)
		if err != nil {
			return nil, false, wrap(err, "damaged index")
		}
		for _, s := range symbols {
			if len(out) == maxListed {
				return out, true, nil
			}
			d.Symbol = s
			out = append(out, d)
		}
	}
	return out, false, rows.Err()
}

// Ranked searches name, name parts, doc line and signature with BM25. With all
// set every word must appear, otherwise any.
func (ix *Index) Ranked(ctx context.Context, words []string, all bool, limit int) ([]Def, error) {
	quoted := make([]string, 0, len(words))
	for _, w := range words {
		if w = strings.ReplaceAll(w, `"`, ""); w != "" {
			quoted = append(quoted, `"`+w+`"*`)
		}
	}
	if len(quoted) == 0 {
		return nil, nil
	}
	op := " OR "
	if all {
		op = " AND "
	}
	match := strings.Join(quoted, op)
	if all {
		match = "{name parts} : (" + match + ")"
	}
	return ix.defs(ctx, `SELECT `+defColumns+` JOIN symbols_fts ON symbols_fts.rowid = s.id
		WHERE symbols_fts MATCH ? ORDER BY bm25(symbols_fts, 10.0, 6.0, 3.0, 1.0), f.path LIMIT ?`, match, limit)
}

// Handle is a remembered place.
type Handle struct {
	ID, Path, Hash string
	Start, End     int
	Name, Recv     string
	Span           string // hash of the lines themselves
}

// SaveHandles remembers places. An ID already used for another place is
// lengthened by the caller's candidates.
func (ix *Index) SaveHandles(ctx context.Context, hs []*Handle, candidates func(*Handle) []string) error {
	if len(hs) == 0 {
		return nil
	}
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "begin")
	}
	defer func() { _ = tx.Rollback() }()
	for _, h := range hs {
		for _, id := range candidates(h) {
			var root, path, hash string
			var start, end int
			err := tx.QueryRowContext(ctx, `SELECT root, path, hash, start, end FROM handles WHERE handle = ?`, id).
				Scan(&root, &path, &hash, &start, &end)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return wrap(err, "handle")
			}
			if err == nil && (root != ix.root || path != h.Path || hash != h.Hash || start != h.Start || end != h.End) {
				continue
			}
			h.ID = id
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO handles VALUES (?,?,?,?,?,?,?,?,?,?)`,
				id, ix.root, h.Path, h.Hash, h.Start, h.End, h.Name, h.Recv, h.Span, time.Now().UnixNano()); err != nil {
				return wrap(err, "handle")
			}
			break
		}
	}
	if err := tx.Commit(); err != nil {
		return wrap(err, "handle")
	}
	return nil
}

// Handle looks a handle of this root up.
func (ix *Index) Handle(ctx context.Context, id string) (*Handle, error) {
	h := &Handle{ID: id}
	err := ix.db.QueryRowContext(ctx, `SELECT path, hash, start, end, name, recv, span FROM handles WHERE handle = ? AND root = ?`, id, ix.root).
		Scan(&h.Path, &h.Hash, &h.Start, &h.End, &h.Name, &h.Recv, &h.Span)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrap(err, "handle")
	}
	return h, nil
}

// SavePage keeps what did not fit into an answer.
func (ix *Index) SavePage(ctx context.Context, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return wrap(err, "page")
	}
	if _, err := ix.db.ExecContext(ctx, `INSERT OR REPLACE INTO pages VALUES (?,?,?,?)`, id, ix.root, b, time.Now().UnixNano()); err != nil {
		return wrap(err, "page")
	}
	return nil
}

// Page loads a kept rest into v; false if there is none.
func (ix *Index) Page(ctx context.Context, id string, v any) (bool, error) {
	var b []byte
	err := ix.db.QueryRowContext(ctx, `SELECT payload FROM pages WHERE id = ? AND root = ?`, id, ix.root).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, wrap(err, "page")
	}
	return true, json.Unmarshal(b, v)
}
