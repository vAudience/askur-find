// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// Similarity probe at ingest. It only reports.
//
// The chunk vectors of each new active memo are compared with the collection
// before the memo is inserted (so that it cannot match itself), and pairs at or
// above the threshold are flagged on the IngestReport. Whether similar means
// duplicate or contradiction is for the caller to decide. Nothing is dropped,
// hidden or changed.

import (
	"context"
	"log/slog"
	"time"
)

// Probe defaults (zero-value ProbeConfig fields).
const (
	defaultProbeThreshold = 0.90
	defaultProbeTopK      = 2
	// probeTimeout bounds the probe's share of a write: the scan grows with the
	// number of active chunks.
	probeTimeout = 2 * time.Second

	logMsgProbeDegraded = "similarity probe degraded (write unaffected)"
	logFieldMemoID      = "memo_id"
	logFieldError       = "error"
)

// SimilarFlag reports one high-similarity pair between a just-ingested memo
// and an existing active memo.
type SimilarFlag struct {
	MemoID      string  `json:"memo_id"`       // the just-ingested memo
	OtherMemoID string  `json:"other_memo_id"` // the existing memo it resembles
	OtherPath   string  `json:"other_path"`    // the existing memo's file path
	Similarity  float64 `json:"similarity"`    // max cosine across chunk pairs
}

// resolveProbeConfig applies use-time defaults.
func resolveProbeConfig(cfg ProbeConfig) ProbeConfig {
	if cfg.Threshold == 0 {
		cfg.Threshold = defaultProbeThreshold
	}
	if cfg.TopK == 0 {
		cfg.TopK = defaultProbeTopK
	}
	return cfg
}

// probeSimilar scores the new memo's chunk vectors against the active,
// non-expired chunks and returns one flag per similar memo, at the highest
// similarity. The memo itself is left out (the old chunks of a changed file are
// still indexed while it is ingested again). A memo without vectors (embedder
// down) probes nothing.
//
// The probe never fails the write it belongs to, nor delays it beyond
// probeTimeout: an internal error becomes a warning and no flags. A lost flag is
// noise, a lost memo is data loss.
func (ing *Ingester) probeSimilar(ctx context.Context, memoID string, vectors map[string][]float32) []SimilarFlag {
	cfg := resolveProbeConfig(ing.probeCfg)
	if !cfg.Enabled || len(vectors) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	best := map[string]SimilarFlag{} // other memo id → max-similarity flag
	for _, vec := range vectors {
		hits, err := ing.store.SearchFiltered(ctx, vec, nil, cfg.TopK)
		if err != nil {
			slog.Warn(logMsgProbeDegraded, logFieldMemoID, memoID, logFieldError, err.Error())
			return nil
		}
		for _, h := range hits {
			if h.Chunk.MemoID == memoID || h.VectorScore < cfg.Threshold {
				continue
			}
			prev, seen := best[h.Chunk.MemoID]
			if !seen || h.VectorScore > prev.Similarity {
				best[h.Chunk.MemoID] = SimilarFlag{
					MemoID:      memoID,
					OtherMemoID: h.Chunk.MemoID,
					Similarity:  h.VectorScore,
				}
			}
		}
	}
	if len(best) == 0 {
		return nil
	}
	ids := make([]string, 0, len(best))
	for id := range best {
		ids = append(ids, id)
	}
	pathByID, err := ing.store.memoCurrentPathByID(ctx, ids)
	if err != nil {
		slog.Warn(logMsgProbeDegraded, logFieldMemoID, memoID, logFieldError, err.Error())
		pathByID = map[string]string{} // flags still useful without paths
	}
	out := make([]SimilarFlag, 0, len(best))
	for id, flag := range best {
		flag.OtherPath = pathByID[id]
		out = append(out, flag)
	}
	return out
}
