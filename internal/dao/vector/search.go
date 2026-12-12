package vector

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

const (
	maxSearchCandidates      = 20
	DefaultMaxCosineDistance = 0.75
	nationalJurisdiction     = "CN"

	searchSQL = `
SELECT r.embedding_config_sha256, r.sealed_at IS NOT NULL,
       c.passage_id, c.document_version_id, c.content_sha256, c.document_type, c.distance
FROM vector_releases AS r
LEFT JOIN LATERAL (
    SELECT p.passage_id, p.document_version_id, p.content_sha256, p.document_type,
           p.embedding <=> $4::text::vector AS distance
    FROM passage_vectors AS p
    WHERE p.release_id = r.release_id
      AND r.sealed_at IS NOT NULL AND r.embedding_config_sha256 = $2
      AND p.jurisdiction_code = $5
      AND ($8 = '' OR p.topic_key = ANY(string_to_array($8, ',')))
      AND (
          (p.document_type = 'statute' AND p.valid_from <= $3::text::date
           AND (p.valid_to IS NULL OR $3::text::date < p.valid_to))
          OR (p.document_type IN ('case', 'faq') AND p.published_on <= $3::text::date
              AND (p.valid_from IS NULL OR p.valid_from <= $3::text::date)
              AND (p.valid_to IS NULL OR $3::text::date < p.valid_to))
      )
      AND (p.embedding <=> $4::text::vector) BETWEEN 0 AND $6::double precision
    ORDER BY distance, p.passage_id
    LIMIT $7
) AS c ON true
WHERE r.release_id = $1
ORDER BY c.distance, c.passage_id`
)

// Candidate identifies a possible match. Callers must verify it against the reviewed source.
type Candidate struct {
	PassageID    int64
	VersionID    int64
	ContentHash  [32]byte
	DocumentType string
	Distance     float64
}

type SearchOptions struct {
	Topics      string
	MaxDistance float64
}

// Search ranks eligible national materials in the pinned, sealed release by cosine distance.
func (s *Store) Search(
	ctx context.Context,
	releaseID int64,
	profileHash [32]byte,
	date string,
	values []float32,
	options SearchOptions,
) ([]Candidate, error) {
	if math.IsNaN(options.MaxDistance) || options.MaxDistance < 0 || options.MaxDistance > 2 {
		return nil, errors.New("invalid maximum cosine distance")
	}
	day, err := time.Parse(time.DateOnly, date)
	if err != nil || day.Year() == 0 || day.Format(time.DateOnly) != date {
		return nil, errors.New("invalid vector search date")
	}
	literal, err := vectorLiteral(values)
	if err != nil {
		return nil, fmt.Errorf("validate search vector: %w", err)
	}
	rows, err := s.db.QueryContext(
		ctx,
		searchSQL,
		releaseID,
		profileHash[:],
		date,
		literal,
		nationalJurisdiction,
		options.MaxDistance,
		maxSearchCandidates,
		options.Topics,
	)
	if err != nil {
		return nil, fmt.Errorf("search vector release %d: %w", releaseID, err)
	}
	defer rows.Close()
	candidates := make([]Candidate, 0, maxSearchCandidates)
	var foundRelease bool
	for rows.Next() {
		foundRelease = true
		var actualProfile, digest []byte
		var sealed bool
		var passageID, versionID sql.NullInt64
		var documentType sql.NullString
		var distance sql.NullFloat64
		if err := rows.Scan(
			&actualProfile,
			&sealed,
			&passageID,
			&versionID,
			&digest,
			&documentType,
			&distance,
		); err != nil {
			return nil, fmt.Errorf("read vector candidate: %w", err)
		}
		if !sealed {
			return nil, ErrUnsealed
		}
		if !bytes.Equal(actualProfile, profileHash[:]) {
			return nil, fmt.Errorf("search vector release %d: %w", releaseID, ErrReleaseMismatch)
		}
		if !passageID.Valid {
			continue
		}
		candidate := Candidate{
			PassageID:    passageID.Int64,
			VersionID:    versionID.Int64,
			DocumentType: documentType.String,
			Distance:     distance.Float64,
		}
		if len(digest) != len(candidate.ContentHash) {
			return nil, fmt.Errorf("invalid content hash for vector passage %d: %w", candidate.PassageID, ErrReleaseMismatch)
		}
		copy(candidate.ContentHash[:], digest)
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read vector candidates: %w", err)
	}
	if !foundRelease {
		return nil, ErrUnsealed
	}
	return candidates, nil
}
