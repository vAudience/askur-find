// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import "time"

// Retrieval parameters with their defaults. The optional fields of
// RetrievalConfig are zero when unset; they are resolved to these at use time.
const (
	// defaultSemanticWeight scales the semantic score in hybrid mode;
	// defaultLexicalWeight is what a chunk the embedder cannot see can reach
	// (see fuseScores).
	defaultSemanticWeight = 0.7
	defaultLexicalWeight  = 0.3

	// Rerank boost weights. Confidence is the strongest relevance proxy
	// (trust-in-prompt), recency a gentle tie-breaker, importance the weakest
	// (it is a retention axis, not a relevance axis).
	defaultConfidenceWeight = 0.3
	defaultImportanceWeight = 0.2
	defaultRecencyWeight    = 0.15

	// defaultRecencyHalfLife is 90 days: memos hold durable knowledge, and a
	// short half-life would penalize facts for being a few weeks old.
	defaultRecencyHalfLife = 90 * 24 * time.Hour

	// rerankFactorFloor hard-bounds the rerank multiplier: no weight config may
	// zero or negate a relevance score (ordering inversion class).
	rerankFactorFloor = 0.2

	// rerankWeightSumLimit bounds (w_conf+w_imp+w_rec)·0.5 at config load so the
	// boost factor stays positive even before the floor.
	rerankWeightSumLimit = 2.0

	// defaultMMRLambda leans relevance-first: mmr = λ·rel − (1−λ)·max_sim.
	defaultMMRLambda = 0.7

	// defaultMaxExpandChars ≈ one max-size chunk of surrounding section context.
	defaultMaxExpandChars = 2000

	// postProcessMultiplier widens the working candidate list when rerank/MMR
	// will reorder it, so the final TopK can draw from beyond the raw cut.
	postProcessMultiplier = 3
)

// retrievalParams is RetrievalConfig with every zero-value resolved to its
// default — the retriever only ever sees resolved values.
type retrievalParams struct {
	semanticWeight   float64
	lexicalWeight    float64
	confidenceWeight float64
	importanceWeight float64
	recencyWeight    float64
	recencyHalfLife  time.Duration
	mmrLambda        float64
	maxExpandChars   int
}

// resolveRetrievalParams applies use-time defaults to the optional config
// fields. An unparsable RecencyHalfLife falls back to the default rather than
// failing retrieval — config validation is the loud path for that.
func resolveRetrievalParams(cfg RetrievalConfig) retrievalParams {
	p := retrievalParams{
		semanticWeight:   cfg.SemanticWeight,
		lexicalWeight:    cfg.LexicalWeight,
		confidenceWeight: cfg.ConfidenceWeight,
		importanceWeight: cfg.ImportanceWeight,
		recencyWeight:    cfg.RecencyWeight,
		recencyHalfLife:  defaultRecencyHalfLife,
		mmrLambda:        cfg.MMRLambda,
		maxExpandChars:   cfg.MaxExpandChars,
	}
	if p.semanticWeight == 0 {
		p.semanticWeight = defaultSemanticWeight
	}
	if p.lexicalWeight == 0 {
		p.lexicalWeight = defaultLexicalWeight
	}
	if p.confidenceWeight == 0 {
		p.confidenceWeight = defaultConfidenceWeight
	}
	if p.importanceWeight == 0 {
		p.importanceWeight = defaultImportanceWeight
	}
	if p.recencyWeight == 0 {
		p.recencyWeight = defaultRecencyWeight
	}
	if cfg.RecencyHalfLife != "" {
		if d, err := time.ParseDuration(cfg.RecencyHalfLife); err == nil && d > 0 {
			p.recencyHalfLife = d
		}
	}
	if p.mmrLambda == 0 {
		p.mmrLambda = defaultMMRLambda
	}
	if p.maxExpandChars == 0 {
		p.maxExpandChars = defaultMaxExpandChars
	}
	return p
}
