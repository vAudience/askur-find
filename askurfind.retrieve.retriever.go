// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"time"

	"github.com/itsatony/go-cuserr"
)

// retriever composes a MetadataStore (filter/list/lexical) and a VectorStore
// (semantic) into the query modes. It is the concrete Retriever.
type retriever struct {
	meta   MetadataStore
	vector VectorStore
	embed  EmbeddingProvider
	params retrievalParams
	now    func() time.Time // injected for deterministic rerank tests
}

// NewRetriever builds a Retriever over the shared store and embedder. The
// retrieval config's optional fields are resolved to defaults here, so
// the retriever only ever works with concrete parameters.
func NewRetriever(meta MetadataStore, vector VectorStore, embed EmbeddingProvider, cfg RetrievalConfig) Retriever {
	return &retriever{
		meta: meta, vector: vector, embed: embed,
		params: resolveRetrievalParams(cfg),
		now:    time.Now,
	}
}

// Retrieve dispatches on mode, then applies the optional post-processing
// pipeline (rerank → MMR diversify → TopK cut → section expansion) to scored
// modes. When a post-pass will reorder, the raw mode result is widened
// (postProcessMultiplier) so the final TopK can draw from beyond the raw cut.
func (r *retriever) Retrieve(ctx context.Context, req RetrieveRequest) ([]ScoredChunk, error) {
	if req.Mode == RetrieveModeList {
		return r.list(ctx, req) // list has no scores: no rerank/MMR/expand
	}

	workReq := req
	if (req.Rerank || req.Diversify) && req.TopK > 0 {
		workReq.TopK = req.TopK * postProcessMultiplier
	}

	var scored []ScoredChunk
	var err error
	switch req.Mode {
	case RetrieveModeLexical:
		scored, err = r.meta.Lexical(ctx, workReq.Query, workReq.Filter, workReq.TopK)
	case RetrieveModeSemantic:
		scored, err = r.semantic(ctx, workReq)
	case RetrieveModeHybrid:
		scored, err = r.hybrid(ctx, workReq)
	case RetrieveModeChain:
		scored, err = r.chain(ctx, workReq)
	default:
		return nil, newModeUnsupportedError(string(req.Mode))
	}
	if err != nil {
		return nil, err
	}
	return r.postProcess(ctx, req, scored)
}

// postProcess runs the opt-in quality passes and enforces the caller's TopK.
func (r *retriever) postProcess(ctx context.Context, req RetrieveRequest, scored []ScoredChunk) ([]ScoredChunk, error) {
	if req.Rerank {
		rerankScored(scored, r.params, r.now())
	}
	if req.Diversify {
		if !req.Rerank {
			// MMR needs [0,1] relevance regardless of which mode produced the
			// raw scores — rerank already normalized when it ran.
			normalizeScores(scored)
			sortScoredDesc(scored)
		}
		diversified, err := mmrSelect(ctx, r.vector, scored, req.TopK, r.params.mmrLambda)
		if err != nil {
			return nil, err
		}
		scored = diversified
	}
	if req.TopK > 0 && len(scored) > req.TopK {
		scored = scored[:req.TopK]
	}
	if req.Expand {
		if err := expandSections(ctx, r.meta, scored, r.params.maxExpandChars); err != nil {
			return nil, err
		}
	}
	return scored, nil
}

func (r *retriever) list(ctx context.Context, req RetrieveRequest) ([]ScoredChunk, error) {
	chunks, err := r.meta.List(ctx, ListRequest{
		Filter: req.Filter, SortBy: SortByCreatedAt, Desc: true, Limit: req.TopK,
	})
	if err != nil {
		return nil, err
	}
	out := make([]ScoredChunk, len(chunks))
	for i, c := range chunks {
		out[i] = ScoredChunk{Chunk: c} // list has no relevance score
	}
	return out, nil
}

func (r *retriever) semantic(ctx context.Context, req RetrieveRequest) ([]ScoredChunk, error) {
	candidates, err := r.meta.Candidates(ctx, req.Filter)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	return r.searchCandidates(ctx, req.Query, candidates, req.TopK)
}

// chain narrows to chunks LITERALLY containing ExactPattern first (recall-lossy
// by design), then ranks ONLY the survivors semantically — "rank the memos that
// actually mention X". Requires both a pattern and a query.
func (r *retriever) chain(ctx context.Context, req RetrieveRequest) ([]ScoredChunk, error) {
	if req.ExactPattern == "" {
		return nil, newChainInputError(errDetailChainPatternRequired)
	}
	if req.Query == "" {
		return nil, newChainInputError(errDetailChainQueryRequired)
	}
	candidates, err := r.meta.CandidatesMatching(ctx, req.Filter, req.ExactPattern)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	return r.searchCandidates(ctx, req.Query, candidates, req.TopK)
}

// searchCandidates embeds the query and ranks the candidates by cosine, for
// semantic and chain mode. Provider errors become ASKUR_FIND_EMBED_FAILED, so
// that callers can branch on the class whatever the provider is.
func (r *retriever) searchCandidates(ctx context.Context, query string, candidates []string, topK int) ([]ScoredChunk, error) {
	if r.embed == nil {
		return nil, newEmbedderAbsentError()
	}
	qvec, err := r.embed.EmbedQuery(ctx, query)
	if err != nil {
		if !cuserr.IsErrorCode(err, errCodeEmbedFailed) {
			err = wrapEmbedError(err, errDetailQueryEmbed)
		}
		return nil, err
	}
	return r.vector.SearchFiltered(ctx, qvec, candidates, topK)
}

// errDetailQueryEmbed marks a query-time embedding failure (vs ingest-time).
const errDetailQueryEmbed = "query embed"

// hybrid runs semantic and lexical search over the same filtered set and fuses
// them with the semantic score leading.
//
// Cosine values of a good and a second-best hit lie close together. A fusion by
// ranks, or a fixed share for the lexical score, therefore lets a chunk that
// merely repeats the words of the query overtake the one that answers it. So
// a lexical score never outranks a semantic one here. It serves chunks the
// embedder has not seen yet, queries it cannot answer because it is down, and
// ties, which go to the literal match. Without an embedder hybrid ranks by words
// instead of failing.
func (r *retriever) hybrid(ctx context.Context, req RetrieveRequest) ([]ScoredChunk, error) {
	// Widen each leg so fusion can surface beyond the final TopK cut.
	legK := req.TopK * hybridLegMultiplier
	lex, err := r.meta.Lexical(ctx, req.Query, req.Filter, legK)
	if err != nil {
		return nil, err
	}
	if r.embed == nil {
		// Lexical-only collection: the same ranking as with the embedder down.
		return r.fuseScores(nil, lex, req.TopK), nil
	}
	semReq := req
	semReq.TopK = legK
	sem, semErr := r.semantic(ctx, semReq)
	if semErr != nil {
		if ctx.Err() == nil && cuserr.IsErrorCode(semErr, errCodeEmbedFailed) {
			// Embedder outage at query time: hybrid's contract is graceful
			// degradation, not failure — rank what lexical can see.
			return r.fuseScores(nil, lex, req.TopK), nil
		}
		return nil, semErr
	}
	return r.fuseScores(sem, lex, req.TopK), nil
}

// hybridLegMultiplier widens each retriever leg before fusion so lower-ranked
// items that both legs agree on can surface.
const hybridLegMultiplier = 5

// lexTieBreakWeight is the epsilon bonus a semantically-scored chunk earns
// from lexical presence: enough to break a genuine cosine tie toward the
// literal match, far too small to flip a real semantic gap.
const lexTieBreakWeight = 0.01

// fuseScores unions the two legs by chunk_id, SEMANTIC-PRIMARY:
//
//	semantically scored:        fused = w_sem·clamp01(cosine) + ε·lexnorm
//	pending-embed (no vector):  fused = w_lex·lexnorm            (fill-in)
//	semantically rejected:      fused = ε·lexnorm                (has a vector,
//	                            didn't make the widened semantic leg)
//	empty semantic leg:         fused = w_lex·lexnorm            (outage path)
//
// bm25 is unbounded, so it is min-max normalized within the retrieved leg. The
// raw scores of both legs stay on the ScoredChunk.
func (r *retriever) fuseScores(sem, lex []ScoredChunk, topK int) []ScoredChunk {
	fused := make(map[string]float64)
	vectorScore := make(map[string]float64)
	lexicalScore := make(map[string]float64)

	for _, sc := range sem {
		fused[sc.Chunk.ID] += r.params.semanticWeight * clamp01(sc.VectorScore)
		vectorScore[sc.Chunk.ID] = sc.VectorScore
	}
	semLegEmpty := len(sem) == 0
	lexNorm := minMaxByID(lex)
	for _, sc := range lex {
		weight := lexTieBreakWeight
		if semLegEmpty || sc.Chunk.EmbedPending {
			weight = r.params.lexicalWeight
		}
		fused[sc.Chunk.ID] += weight * lexNorm[sc.Chunk.ID]
		lexicalScore[sc.Chunk.ID] = sc.LexicalScore
	}

	// Build result directly from the two legs' chunk payloads — no extra fetch,
	// since both legs already carry the full Chunk.
	payload := make(map[string]Chunk, len(sem)+len(lex))
	for _, sc := range sem {
		payload[sc.Chunk.ID] = sc.Chunk
	}
	for _, sc := range lex {
		payload[sc.Chunk.ID] = sc.Chunk
	}
	ids := topScoreIDs(fused, topK) // ordered by fused score desc
	out := make([]ScoredChunk, 0, len(ids))
	for _, id := range ids {
		out = append(out, ScoredChunk{
			Chunk:        payload[id],
			Score:        fused[id],
			VectorScore:  vectorScore[id],
			LexicalScore: lexicalScore[id],
		})
	}
	return out
}

// clamp01 bounds a cosine into [0,1]: in the fusion, negative similarity counts
// as none.
func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// minMaxByID min-max normalizes a leg's Scores to [0,1] keyed by chunk ID
// (single-element or zero-spread legs normalize to 1.0).
func minMaxByID(leg []ScoredChunk) map[string]float64 {
	out := make(map[string]float64, len(leg))
	if len(leg) == 0 {
		return out
	}
	minS, maxS := leg[0].Score, leg[0].Score
	for _, sc := range leg[1:] {
		if sc.Score < minS {
			minS = sc.Score
		}
		if sc.Score > maxS {
			maxS = sc.Score
		}
	}
	spread := maxS - minS
	for _, sc := range leg {
		if spread <= 0 {
			out[sc.Chunk.ID] = 1.0
			continue
		}
		out[sc.Chunk.ID] = (sc.Score - minS) / spread
	}
	return out
}
