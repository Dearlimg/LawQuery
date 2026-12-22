package corpus

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

// Read cases separately so statutes cannot crowd them out of the candidate pool.
const casePassagesSQL = `
SELECT p.passage_id, v.id, v.title, v.source_url, p.topic_key, p.start_byte, p.end_byte,
       ` + excerptSQL + `, p.content_sha256
FROM release_passages p
JOIN corpus_releases r ON r.id = p.release_id
JOIN source_documents s ON s.id = p.source_document_id
JOIN document_versions v ON v.id = p.document_version_id AND v.source_document_id = s.id
WHERE r.id = ? AND r.status = 'ready' AND r.verified_through = CAST(? AS DATE)
  AND s.document_type = 'case' AND s.jurisdiction_code = ?
  AND v.review_status = 'approved' AND v.withdrawn_at IS NULL
  AND v.published_on <= r.verified_through
  AND (v.valid_from IS NULL OR v.valid_from <= r.verified_through)
  AND (v.valid_to IS NULL OR r.verified_through < v.valid_to)
  AND p.end_byte <= OCTET_LENGTH(v.body) AND p.end_byte - p.start_byte <= ?
ORDER BY p.passage_id LIMIT ?`

// Count and search share the same eligibility, URL and passage integrity checks.
func (r *Repository) visitCases(ctx context.Context, s Snapshot, visit func(int64, Citation)) error {
	id, err := strconv.ParseInt(s.ID, 10, 64)
	if err != nil || id <= 0 || !validCivilDate(s.VerifiedOn) {
		return ErrNoSnapshot
	}
	rows, err := r.db.QueryContext(
		ctx,
		casePassagesSQL,
		id,
		s.VerifiedOn,
		nationalJurisdiction,
		maxExcerptBytes,
		maxIndexedPassages+1,
	)
	if err != nil {
		return err
	}
	defer rows.Close()
	for n := 0; rows.Next(); n++ {
		if n >= maxIndexedPassages {
			return errors.New("case index exceeds passage limit")
		}
		var passageID int64
		var excerpt, digest []byte
		c := Citation{DocumentType: DocumentCase}
		if err := rows.Scan(
			&passageID,
			&c.VersionID,
			&c.Title,
			&c.SourceURL,
			&c.Topic,
			&c.StartByte,
			&c.EndByte,
			&excerpt,
			&digest,
		); err != nil {
			return err
		}
		if !publicSourceURL(c.SourceURL) || !verifiedExcerpt(c.StartByte, c.EndByte, excerpt, digest) {
			continue
		}
		c.ID = strconv.FormatInt(passageID, 10)
		c.Excerpt = string(excerpt)
		visit(passageID, c)
	}
	return rows.Err()
}

// CaseCount counts distinct reviewed case documents, not their individual paragraphs.
func (r *Repository) CaseCount(ctx context.Context, s Snapshot) (int, error) {
	versions := make(map[string]bool)
	err := r.visitCases(ctx, s, func(_ int64, c Citation) { versions[c.VersionID] = true })
	if err != nil {
		return 0, err
	}
	return len(versions), nil
}

// SearchCases uses the existing BM25 ranker on the small pinned case collection.
// Keep the best matching passage per document with its original locator intact.
func (r *Repository) SearchCases(ctx context.Context, s Snapshot, query string) ([]Citation, error) {
	query = strings.TrimSpace(query)
	if query == "" || len(query) > maxKeywordBytes {
		return []Citation{}, nil
	}
	var index lexicalIndex
	passages := make(map[int64]Citation)
	err := r.visitCases(ctx, s, func(id int64, c Citation) {
		passages[id] = c
		var doc lexicalDoc
		doc.ref.PassageID = id
		index.add(doc, c.Title+" "+c.Excerpt)
	})
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	results := make([]Citation, 0, min(len(passages), MaxSearchResults))
	for _, hit := range index.rank(query, nil) {
		c := passages[hit.PassageID]
		if !seen[c.VersionID] {
			results = append(results, c)
			seen[c.VersionID] = true
		}
		if len(results) == MaxSearchResults {
			break
		}
	}
	return results, nil
}
