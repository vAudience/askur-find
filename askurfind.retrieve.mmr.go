// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import "context"

// mmrSelect greedily picks up to topK chunks by Maximal Marginal Relevance:
//
//	mmr = λ·rel − (1−λ)·max_sim(candidate, already-selected)
//
// Relevance is the post-processed Score — normalized to [0,1], and when Rerank
// ran first, scaled by its boost factor (bounded [0.2, ~1.3]); it stays
// monotone in relevance either way, the λ balance just tilts slightly
// relevance-heavy after a boost. Similarity is cosine between stored chunk
// vectors. Chunks WITHOUT a vector (pending embedding) are
// diversity-NEUTRAL — they pay no similarity penalty but earn no diversity
// bonus, ranking purely by λ·rel. Treating them as maximally diverse instead
// would flood results with un-embedded chunks during an embedder outage.
//
// The input must be sorted descending by Score (the first pick is the head).
// O(topK·n) similarity comparisons at n≈dozens — negligible.
func mmrSelect(ctx context.Context, vector VectorStore, scored []ScoredChunk, topK int, lambda float64) ([]ScoredChunk, error) {
	if topK <= 0 || len(scored) <= 1 || len(scored) <= topK {
		return scored, nil
	}
	ids := make([]string, len(scored))
	for i, sc := range scored {
		ids[i] = sc.Chunk.ID
	}
	vectors, err := vector.VectorsByChunkID(ctx, ids)
	if err != nil {
		return nil, err
	}

	selected := make([]ScoredChunk, 0, topK)
	remaining := make([]ScoredChunk, len(scored))
	copy(remaining, scored)

	for len(selected) < topK && len(remaining) > 0 {
		bestIdx, bestVal := 0, mmrNegInf
		for i, cand := range remaining {
			val := lambda * cand.Score
			if vec, ok := vectors[cand.Chunk.ID]; ok {
				val -= (1 - lambda) * maxSimToSelected(vec, selected, vectors)
			}
			if val > bestVal {
				bestIdx, bestVal = i, val
			}
		}
		selected = append(selected, remaining[bestIdx])
		remaining = append(remaining[:bestIdx], remaining[bestIdx+1:]...)
	}
	return selected, nil
}

// mmrNegInf is a sentinel below any reachable MMR value (scores are normalized
// to [0,1], similarity to [-1,1]).
const mmrNegInf = -1e18

// maxSimToSelected returns the highest cosine similarity between vec and any
// already-selected chunk that has a vector. Empty selection → 0 (no penalty).
func maxSimToSelected(vec []float32, selected []ScoredChunk, vectors map[string][]float32) float64 {
	maxSim := 0.0
	for _, sel := range selected {
		selVec, ok := vectors[sel.Chunk.ID]
		if !ok || len(selVec) != len(vec) {
			continue
		}
		if sim := dot(vec, selVec); sim > maxSim {
			maxSim = sim
		}
	}
	return maxSim
}
