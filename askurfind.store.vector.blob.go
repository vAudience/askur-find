// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"encoding/binary"
	"math"
	"strconv"
	"strings"
)

// float32 little-endian byte width.
const float32Bytes = 4

// encodeVector serializes a []float32 to little-endian bytes for BLOB storage.
func encodeVector(v []float32) []byte {
	buf := make([]byte, len(v)*float32Bytes)
	for i, x := range v {
		binary.LittleEndian.PutUint32(buf[i*float32Bytes:], math.Float32bits(x))
	}
	return buf
}

// decodeVector reverses encodeVector, validating the byte length is a whole
// number of float32s.
func decodeVector(b []byte) ([]float32, bool) {
	if len(b)%float32Bytes != 0 {
		return nil, false
	}
	out := make([]float32, len(b)/float32Bytes)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*float32Bytes:]))
	}
	return out, true
}

const sqlSelectVectors = `SELECT chunk_id, vector FROM chunks WHERE chunk_id IN (%s)`

// SearchFiltered scores the query vector against only the candidate chunks
// (filter-first) and returns the top-K by cosine. Vectors are L2-normalized at
// ingest, so cosine == dot product. candidateIDs == nil falls back to the
// default candidate set (all ACTIVE, non-expired chunks), not literally all rows.
func (s *Store) SearchFiltered(ctx context.Context, query []float32, candidateIDs []string, topK int) ([]ScoredChunk, error) {
	if len(query) != s.dimensions {
		return nil, newDimMismatchError(strconv.Itoa(s.dimensions), strconv.Itoa(len(query)))
	}
	ids := candidateIDs
	if ids == nil {
		all, err := s.Candidates(ctx, Filter{})
		if err != nil {
			return nil, err
		}
		ids = all
	}
	if len(ids) == 0 {
		return nil, nil
	}

	scores := make(map[string]float64)
	for _, batch := range batchStrings(ids, inClauseBatch) {
		if err := s.scoreBatch(ctx, query, batch, scores); err != nil {
			return nil, err
		}
	}
	rankedIDs := topScoreIDs(scores, topK)
	return s.chunksToScored(ctx, rankedIDs, scores, scoreKindVector)
}

// scoreBatch loads the vectors of a batch of chunk IDs and adds their cosine
// scores.
func (s *Store) scoreBatch(ctx context.Context, query []float32, batch []string, scores map[string]float64) error {
	stmt := strings.Replace(sqlSelectVectors, "%s", repeatPlaceholders(len(batch)), 1)
	args := make([]any, len(batch))
	for i, id := range batch {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, stmt, args...)
	if err != nil {
		return wrapStoreError(err, "select vectors")
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var blob []byte
		if err := rows.Scan(&id, &blob); err != nil {
			return wrapStoreError(err, "scan vector")
		}
		if blob == nil {
			continue // NULL vector = pending embedding: cannot score, lexical still covers it
		}
		vec, ok := decodeVector(blob)
		if !ok || len(vec) != len(query) {
			continue // skip corrupt / dimension-mismatched rows rather than poison ranking
		}
		scores[id] = dot(query, vec)
	}
	return rows.Err()
}
