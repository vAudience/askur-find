// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"math"
	"sort"
	"time"
)

// normalizeScores normalizes the candidates' Score fields to [0,1] in place by
// clamping negatives to zero and dividing by the maximum (MAX-SCALE, not
// min-max). This is the shared primitive rerank and MMR both depend on: raw
// scores are mode-dependent (fused ≈ 0.x, cosine ≈ 0.3–0.9, negated BM25
// unbounded) — without normalization the rerank multiplier's strength varies
// by mode and MMR's diversity term dominates outright.
//
// Dividing by the maximum keeps the ratios of the scores. Min-max would map the
// lowest candidate to 0 and stretch near-ties apart (0.97 and 1.00 become 0 and
// 1), so that metadata could never decide between them, which is what the rerank
// is for. Negative scores become 0 ("nothing found"); a list without any positive
// score becomes all 1.0, so that boosts still count.
func normalizeScores(scored []ScoredChunk) {
	if len(scored) == 0 {
		return
	}
	maxS := 0.0
	for i := range scored {
		if scored[i].Score < 0 {
			scored[i].Score = 0
		}
		if scored[i].Score > maxS {
			maxS = scored[i].Score
		}
	}
	for i := range scored {
		if maxS <= 0 {
			scored[i].Score = 1.0
			continue
		}
		scored[i].Score /= maxS
	}
}

// rerankScored applies the metadata boost to a scored list and re-sorts it
// descending. Scores are normalized first (see normalizeScores), then each
// chunk's factor is computed from centered confidence / importance / recency
// signals so neutral metadata (0.5 / half-life-old) leaves ordering untouched:
//
//	recency = 0.5^(age / half_life)
//	factor  = 1 + w_conf·(conf−0.5) + w_imp·(imp−0.5) + w_rec·(recency−0.5)
//	final   = norm(score) · max(factor, rerankFactorFloor)
//
// The factor is exposed on ScoredChunk.RerankFactor for auditability.
func rerankScored(scored []ScoredChunk, p retrievalParams, now time.Time) {
	if len(scored) == 0 {
		return
	}
	normalizeScores(scored)
	for i := range scored {
		factor := rerankFactor(&scored[i].Chunk.Frontmatter, p, now)
		scored[i].RerankFactor = factor
		scored[i].Score *= factor
	}
	sortScoredDesc(scored)
}

// rerankFactor computes one chunk's multiplicative boost, floored to stay
// positive under any weight configuration.
func rerankFactor(fm *MemoFrontmatter, p retrievalParams, now time.Time) float64 {
	recency := recencyScore(fm.CreatedAt, now, p.recencyHalfLife)
	factor := 1 +
		p.confidenceWeight*(fm.Confidence-rerankCenter) +
		p.importanceWeight*(fm.Importance-rerankCenter) +
		p.recencyWeight*(recency-rerankCenter)
	return math.Max(factor, rerankFactorFloor)
}

// rerankCenter centers the boost signals: a 0.5 confidence/importance and a
// exactly-one-half-life-old memo contribute nothing.
const rerankCenter = 0.5

// recencyScore is the half-life decay of age: 1.0 now, 0.5 at one half-life,
// 0.25 at two. A zero/future CreatedAt clamps to 1.0 (never boosts above new).
func recencyScore(createdAt, now time.Time, halfLife time.Duration) float64 {
	if halfLife <= 0 {
		return rerankCenter // degenerate config: recency contributes nothing
	}
	age := now.Sub(createdAt)
	if age <= 0 {
		return 1.0
	}
	return math.Pow(0.5, float64(age)/float64(halfLife))
}

// sortScoredDesc orders by Score descending, ties broken by chunk ID for
// deterministic output.
func sortScoredDesc(scored []ScoredChunk) {
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].Score != scored[j].Score {
			return scored[i].Score > scored[j].Score
		}
		return scored[i].Chunk.ID < scored[j].Chunk.ID
	})
}
