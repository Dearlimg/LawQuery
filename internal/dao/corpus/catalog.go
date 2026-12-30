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

const catalogBase = eligibleStatutesSQL + `,
candidates AS (
 SELECT e.*, COUNT(*) OVER (PARTITION BY e.source_id) AS candidate_count FROM eligible e
)`
const catalogFrom = `
FROM candidates c JOIN document_versions v ON v.id=c.version_id
JOIN release_passages p` + joinPassageSQL + `
WHERE c.candidate_count=1 AND COALESCE(OCTET_LENGTH(v.transition_note),0)=0
 AND p.end_byte<=OCTET_LENGTH(v.body) AND p.end_byte-p.start_byte<=?
`
const catalogSQL = catalogBase + `
SELECT v.title, COUNT(DISTINCT p.article_key), DATE_FORMAT(v.valid_from,'%Y-%m-%d')
` + catalogFrom + `
GROUP BY v.id, v.title, v.valid_from ORDER BY v.id LIMIT ? OFFSET ?`

type GraphNode struct {
	Title    string   `json:"title"`
	Topic    string   `json:"topic"`
	Articles []string `json:"articles"`
}

type Graph struct {
	Snapshot   string      `json:"snapshot"`
	VerifiedOn string      `json:"verified_on"`
	Nodes      []GraphNode `json:"nodes"`
}

// Graph groups the same eligible passages as the Agent catalog by indexed topic.
func (r *Repository) Graph(ctx context.Context) (Graph, error) {
	s, err := r.Active(ctx)
	if err != nil {
		return Graph{}, err
	}
	const query = catalogBase + `
 SELECT v.id,v.title,COALESCE(p.topic_key,''),p.article_key` + catalogFrom + `
 AND p.article_key IS NOT NULL
 GROUP BY v.id,v.title,p.topic_key,p.article_key
 ORDER BY v.id,p.topic_key,MIN(p.start_byte)`
	rows, err := r.db.QueryContext(
		ctx,
		query,
		s.ID,
		s.VerifiedOn,
		nationalJurisdiction,
		s.VerifiedOn,
		s.VerifiedOn,
		maxExcerptBytes,
	)
	if err != nil {
		return Graph{}, err
	}
	defer rows.Close()
	g := Graph{Snapshot: s.ID, VerifiedOn: s.VerifiedOn, Nodes: []GraphNode{}}
	var previous int64
	var node *GraphNode
	for rows.Next() {
		var id int64
		var title, topic, key string
		if err := rows.Scan(&id, &title, &topic, &key); err != nil {
			return Graph{}, err
		}
		if node == nil || id != previous || node.Topic != topic {
			g.Nodes = append(g.Nodes, GraphNode{Title: title, Topic: topic})
			node = &g.Nodes[len(g.Nodes)-1]
			previous = id
		}
		node.Articles = append(node.Articles, key)
	}
	return g, rows.Err()
}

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
