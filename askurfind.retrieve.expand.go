// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"strings"
)

// expandSections fills ScoredChunk.ExpandedText for each hit by merging the
// hit's CONTIGUOUS sibling chunks (same memo, same heading section, adjacent
// seq) up to maxChars — coherent surrounding context, not a bare matched chunk.
//
// Sibling chunks are fetched in one batched query for all hits. When several
// hits land in the same section, only the highest-ranked one carries its text:
// the expansion usually goes into a prompt with a budget, which duplicates would
// waste. Chunk.Text is never changed.
func expandSections(ctx context.Context, meta MetadataStore, scored []ScoredChunk, maxChars int) error {
	if len(scored) == 0 || maxChars <= 0 {
		return nil
	}
	memoIDs := make([]string, 0, len(scored))
	seen := make(map[string]bool, len(scored))
	for _, sc := range scored {
		if !seen[sc.Chunk.MemoID] {
			seen[sc.Chunk.MemoID] = true
			memoIDs = append(memoIDs, sc.Chunk.MemoID)
		}
	}
	siblings, err := meta.ChunksByMemoIDs(ctx, memoIDs)
	if err != nil {
		return err
	}

	claimed := make(map[string]bool) // memoID + "\x00" + joined heading path
	for i := range scored {
		key := sectionKey(&scored[i].Chunk)
		if claimed[key] {
			continue // a higher-ranked hit already carries this section
		}
		claimed[key] = true
		scored[i].ExpandedText = mergeSection(&scored[i].Chunk, siblings[scored[i].Chunk.MemoID], maxChars)
	}
	return nil
}

// sectionKeySep joins memo ID and heading path into a collision-free map key.
const sectionKeySep = "\x00"

func sectionKey(c *Chunk) string {
	return c.MemoID + sectionKeySep + strings.Join(c.HeadingPath, sectionKeySep)
}

// mergeSection concatenates the contiguous run of same-section chunks around
// the hit (siblings must be seq-ordered), bounded by maxChars. Growth
// alternates around the hit — one chunk after, one before — so context stays
// centered rather than trailing off one side.
func mergeSection(hit *Chunk, siblings []Chunk, maxChars int) string {
	hitIdx := -1
	for i := range siblings {
		if siblings[i].ID == hit.ID {
			hitIdx = i
			break
		}
	}
	if hitIdx == -1 {
		return "" // index churn between fetch and expand; hit text still stands
	}
	lo, hi := hitIdx, hitIdx // inclusive window bounds
	size := len(siblings[hitIdx].Text)
	for {
		grew := false
		if next := hi + 1; next < len(siblings) && sameSection(&siblings[next], hit) &&
			siblings[next].Seq == siblings[hi].Seq+1 && size+len(siblings[next].Text) <= maxChars {
			hi, size = next, size+len(siblings[next].Text)
			grew = true
		}
		if prev := lo - 1; prev >= 0 && sameSection(&siblings[prev], hit) &&
			siblings[prev].Seq == siblings[lo].Seq-1 && size+len(siblings[prev].Text) <= maxChars {
			lo, size = prev, size+len(siblings[prev].Text)
			grew = true
		}
		if !grew {
			break
		}
	}
	if lo == hi {
		return "" // no siblings joined: ExpandedText would just duplicate Text
	}
	parts := make([]string, 0, hi-lo+1)
	for i := lo; i <= hi; i++ {
		parts = append(parts, siblings[i].Text)
	}
	return strings.Join(parts, expandJoinSep)
}

// expandJoinSep re-joins section chunks; chunk boundaries fell on block
// boundaries at chunking time, so a blank line restores readable structure.
const expandJoinSep = "\n\n"

func sameSection(c, hit *Chunk) bool {
	if len(c.HeadingPath) != len(hit.HeadingPath) {
		return false
	}
	for i := range c.HeadingPath {
		if c.HeadingPath[i] != hit.HeadingPath[i] {
			return false
		}
	}
	return true
}
