package corpus

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"LawQuery/internal/dao/vector"
	"LawQuery/pkg/embedding"
)

const semanticTimeout = 5 * time.Second

type semanticSearch struct {
	index    *vector.Store
	embedder Embedder
	profile  [32]byte
}

func NewWithSemantic(db, postgres *sql.DB, embedder Embedder, profile embedding.Profile) *Repository {
	return &Repository{db: db, semantic: &semanticSearch{
		index: vector.New(postgres), embedder: embedder, profile: profile.Digest(),
	}}
}

func (r *Repository) vectorFind(
	ctx context.Context, snapshot Snapshot, releaseID int64, date, keyword string,
	options vector.SearchOptions, diagnostics bool,
) ([]Citation, error) {
	semantic := r.semantic
	if semantic == nil || semantic.embedder == nil || snapshot.profile != semantic.profile {
		return nil, errors.New("vector search requires the same embedding profile as the active snapshot")
	}
	ctx, cancel := context.WithTimeout(ctx, semanticTimeout)
	defer cancel()
	values, err := semantic.embedder.Embed(ctx, keyword, embedding.Query)
	if err != nil {
		return nil, err
	}
	candidates, err := semantic.index.Search(ctx, releaseID, semantic.profile, date, values, options)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return []Citation{}, nil
	}
	return r.verifyCandidates(ctx, releaseID, date, options.Topics, candidates, diagnostics)
}

func (r *Repository) verifyCandidates(
	ctx context.Context, releaseID int64, date, topics string, candidates []vector.Candidate, diagnostics bool,
) ([]Citation, error) {
	placeholders := make([]string, 0, len(candidates))
	args := []any{releaseID, date, nationalJurisdiction, date, date, maxExcerptBytes,
		releaseID, nationalJurisdiction, topics, topics, date, date, date}
	expected := make(map[int64]vector.Candidate, len(candidates))
	for _, candidate := range candidates {
		placeholders = append(placeholders, "?")
		args = append(args, candidate.PassageID)
		expected[candidate.PassageID] = candidate
	}
	rows, err := r.db.QueryContext(ctx, verifiedCandidatesSQL+strings.Join(placeholders, ",")+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	checked := make(map[int64]Citation, len(candidates))
	for rows.Next() {
		var citation Citation
		var passageID, versionID int64
		var excerpt, digest []byte
		if err := rows.Scan(&passageID, &versionID, &citation.DocumentType, &citation.Title, &citation.SourceURL,
			&citation.Article, &citation.StartByte, &citation.EndByte, &excerpt, &digest, &citation.Topic); err != nil {
			return nil, err
		}
		want := expected[passageID]
		if want.VersionID != versionID || want.DocumentType != citation.DocumentType ||
			!bytes.Equal(want.ContentHash[:], digest) || !verifiedExcerpt(citation.StartByte, citation.EndByte, excerpt, digest) ||
			!publicSourceURL(citation.SourceURL) {
			continue
		}
		citation.ID = strconv.FormatInt(passageID, 10)
		citation.VersionID = strconv.FormatInt(versionID, 10)
		citation.Excerpt = string(excerpt)
		if diagnostics {
			citation.VectorDistance = &want.Distance
		}
		checked[passageID] = citation
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return selectCitations(candidates, checked), nil
}

func selectCitations(candidates []vector.Candidate, checked map[int64]Citation) []Citation {
	result := make([]Citation, 0, min(len(checked), maxKeywordCitations))
	for _, candidate := range candidates {
		item, ok := checked[candidate.PassageID]
		if !ok {
			continue
		}
		result = append(result, item)
		if len(result) == maxKeywordCitations {
			break
		}
	}
	return result
}

// Joining the MySQL documents again rejects withdrawn, inconsistent or out-of-date
// sources even when the PostgreSQL candidate index still contains the old row.
const verifiedCandidatesSQL = eligibleStatutesSQL + `,
statute_versions AS (
    SELECT version_id, COUNT(*) OVER (PARTITION BY source_id) AS active_count FROM eligible
)
SELECT p.passage_id, v.id, s.document_type, v.title, v.source_url, COALESCE(p.article_key, ''),
       p.start_byte, p.end_byte, ` + excerptSQL + `, p.content_sha256, p.topic_key
FROM release_passages p
JOIN source_documents s ON s.id = p.source_document_id
JOIN document_versions v ON v.id = p.document_version_id
LEFT JOIN statute_versions current_statute ON current_statute.version_id = v.id
WHERE p.end_byte <= OCTET_LENGTH(v.body) AND p.end_byte - p.start_byte <= ?
  AND p.release_id = ? AND s.jurisdiction_code = ?
  AND (? = '' OR FIND_IN_SET(p.topic_key, ?) > 0)
  AND v.review_status = 'approved' AND v.withdrawn_at IS NULL
  AND (s.document_type = 'statute' AND current_statute.active_count = 1
         AND COALESCE(OCTET_LENGTH(v.transition_note), 0) = 0
       OR s.document_type IN ('case', 'faq') AND v.published_on <= CAST(? AS DATE)
         AND (v.valid_from IS NULL OR v.valid_from <= CAST(? AS DATE))
         AND (v.valid_to IS NULL OR CAST(? AS DATE) < v.valid_to))
  AND p.passage_id IN (`
