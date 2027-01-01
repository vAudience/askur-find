// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"strings"
	"unicode"
)

// Exact duplicates are noticed at ingest and only reported.
//
// The fingerprint of a chunk is the hash of its normalized text (case folded,
// punctuation stripped, whitespace collapsed): text copied by machine collides
// on it, ordinary distinct prose does not. Nothing is dropped or hidden, since
// the memo files are the source of truth; what to do about a duplicate is for
// the caller to decide. Merely similar memos are the similarity probe's
// subject (askurfind.ingest.probe.go).

// dedupMinNormChars is the minimum normalized length worth fingerprinting:
// short chunks ("done", a bare heading) collide constantly and mean nothing.
const dedupMinNormChars = 32

// NearDupPair reports that a just-ingested memo shares at least one normalized
// chunk fingerprint with an existing active memo.
type NearDupPair struct {
	MemoID    string `json:"memo_id"`     // the just-ingested memo
	DupMemoID string `json:"dup_memo_id"` // the pre-existing memo it collides with
	DupPath   string `json:"dup_path"`    // the colliding memo's file path
}

// dedupNormHash returns the normalized-text fingerprint, or ok=false when the
// normalized text is too short to fingerprint meaningfully.
func dedupNormHash(text string) (string, bool) {
	norm := normalizeDedupText(text)
	if len(norm) < dedupMinNormChars {
		return "", false
	}
	return contentHash(norm), true
}

// normalizeDedupText casefolds, strips punctuation/symbols, and collapses all
// whitespace runs to single spaces — the equivalence class under which
// mechanically duplicated content collides.
func normalizeDedupText(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	pendingSpace := false
	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.IsSpace(r):
			pendingSpace = b.Len() > 0
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if pendingSpace {
				b.WriteByte(' ')
				pendingSpace = false
			}
			b.WriteRune(r)
		default:
			// punctuation/symbols: dropped, but they still separate words so
			// "a.b" and "a b" normalize identically.
			pendingSpace = b.Len() > 0
		}
	}
	return b.String()
}

// sqlDuplicateMemos finds ACTIVE memos (other than the given one) sharing any
// norm_hash with the given memo's chunks, deduplicated to one row per memo.
const sqlDuplicateMemos = `
SELECT DISTINCT c2.memo_id, m.path
FROM chunks c1
JOIN chunks c2 ON c2.norm_hash = c1.norm_hash AND c2.memo_id != c1.memo_id
JOIN memos m ON m.memo_id = c2.memo_id
WHERE c1.memo_id = ? AND c1.norm_hash IS NOT NULL
  AND c1.status = ? AND c2.status = ?`

// duplicateMemos returns the active memos colliding with memoID's fingerprints.
func (s *Store) duplicateMemos(ctx context.Context, memoID string) ([]NearDupPair, error) {
	rows, err := s.db.QueryContext(ctx, sqlDuplicateMemos,
		memoID, string(MemoStatusActive), string(MemoStatusActive))
	if err != nil {
		return nil, wrapStoreError(err, "duplicate-memo query")
	}
	defer func() { _ = rows.Close() }()
	var out []NearDupPair
	for rows.Next() {
		p := NearDupPair{MemoID: memoID}
		if err := rows.Scan(&p.DupMemoID, &p.DupPath); err != nil {
			return nil, wrapStoreError(err, "scan duplicate memo")
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStoreError(err, "iterate duplicate memos")
	}
	return out, nil
}
