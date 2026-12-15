package corpus

import (
	"context"
	"strconv"
)

// Coverage describes indexed articles only. It is never an authority for a claim.
type Coverage struct {
	Title     string `json:"title"`
	Articles  int    `json:"articles"`
	ValidFrom string `json:"valid_from"`
}

const CatalogPageSize = 16

const catalogSQL = eligibleStatutesSQL + `,
candidates AS (
 SELECT e.*, COUNT(*) OVER (PARTITION BY e.source_id) AS candidate_count FROM eligible e
)
SELECT v.title, COUNT(DISTINCT p.article_key), DATE_FORMAT(v.valid_from,'%Y-%m-%d')
FROM candidates c JOIN document_versions v ON v.id=c.version_id
JOIN release_passages p` + joinPassageSQL + `
WHERE c.candidate_count=1 AND COALESCE(OCTET_LENGTH(v.transition_note),0)=0
 AND p.end_byte<=OCTET_LENGTH(v.body) AND p.end_byte-p.start_byte<=?
GROUP BY v.id, v.title, v.valid_from ORDER BY v.id LIMIT ? OFFSET ?`

// Catalog uses the pinned release, returns one extra row to signal another page.
func (r *Repository) Catalog(ctx context.Context, s Snapshot, offset int) ([]Coverage, error) {
	id, err := strconv.ParseInt(s.ID, 10, 64)
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(
		ctx,
		catalogSQL,
		id,
		s.VerifiedOn,
		nationalJurisdiction,
		s.VerifiedOn,
		s.VerifiedOn,
		maxExcerptBytes,
		CatalogPageSize+1,
		offset,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	docs := []Coverage{}
	for rows.Next() {
		var d Coverage
		if err := rows.Scan(&d.Title, &d.Articles, &d.ValidFrom); err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, rows.Err()
}
