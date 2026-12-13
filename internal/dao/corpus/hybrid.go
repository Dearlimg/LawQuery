package corpus

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"LawQuery/internal/dao/vector"
)

const (
	bm25K              = 1.2
	bm25B              = 0.75
	rankConstant       = 60
	baseResults        = 3
	minSharedTerms     = 2
	maxIndexedPassages = 30000
)

type lexicalDoc struct {
	ref    vector.Candidate
	topic  string
	length int
}
type posting struct{ doc, count int }
type lexicalIndex struct {
	release int64
	date    string
	docs    []lexicalDoc
	terms   map[string][]posting
	total   int
}

// Bigrams preserve Chinese legal terms without requiring a segmentation service.
func terms(text string) map[string]int {
	counts := make(map[string]int)
	var prev rune
	for _, r := range strings.ToLower(text) {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			prev = 0
			continue
		}
		if prev != 0 {
			counts[string([]rune{prev, r})]++
		}
		prev = r
	}
	return counts
}

func (idx *lexicalIndex) add(doc lexicalDoc, text string) {
	if idx.terms == nil {
		idx.terms = make(map[string][]posting)
	}
	for term, count := range terms(text) {
		doc.length += count
		idx.terms[term] = append(idx.terms[term], posting{len(idx.docs), count})
	}
	idx.total += doc.length
	idx.docs = append(idx.docs, doc)
}

func (idx *lexicalIndex) rank(query string, topics []string) []vector.Candidate {
	if idx.total == 0 {
		return nil
	}
	size := float64(len(idx.docs))
	avg := float64(idx.total) / size
	scores := make(map[int]float64)
	keys := terms(query)
	for _, term := range slices.Sorted(maps.Keys(keys)) {
		list := idx.terms[term]
		idf := math.Log(1 + (size-float64(len(list))+0.5)/(float64(len(list))+0.5))
		for _, p := range list {
			doc := idx.docs[p.doc]
			if len(topics) > 0 && !slices.Contains(topics, doc.topic) {
				continue
			}
			tf := float64(p.count)
			scale := 1 - bm25B + bm25B*float64(doc.length)/avg
			scores[p.doc] += idf * tf * (bm25K + 1) / (tf + bm25K*scale)
		}
	}
	ids := make([]int, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int) int {
		return cmp.Or(cmp.Compare(scores[b], scores[a]), cmp.Compare(a, b))
	})
	var out []vector.Candidate
	for _, id := range ids[:min(len(ids), maxKeywordCandidates)] {
		out = append(out, idx.docs[id].ref)
	}
	return out
}

// WarmIndex avoids making the first consultation pay the full indexing cost.
func (r *Repository) WarmIndex(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	s, err := r.Active(ctx)
	if err != nil {
		return err
	}
	id, err := strconv.ParseInt(s.ID, 10, 64)
	if err != nil {
		return err
	}
	_, err = r.lexicalFind(ctx, s, id, s.VerifiedOn, Query{})
	return err
}

// Cache one immutable release/day. Recheck every selected ID against MySQL on every request.
// Off-date searches don't displace the current index.
func (r *Repository) lexicalFind(ctx context.Context, s Snapshot, release int64, date string, q Query) ([]Citation, error) {
	slot := &r.lexical
	if date != s.VerifiedOn {
		slot = &r.historical
	}
	idx := slot.Load()
	if idx == nil || idx.release != release || idx.date != date {
		if !r.building.CompareAndSwap(false, true) {
			return nil, nil
		}
		defer r.building.Store(false)
		var err error
		idx, err = r.loadIndex(ctx, release, date)
		if err != nil || idx == nil {
			return nil, err
		}
		slot.Store(idx)
	}
	refs := idx.rank(q.Keyword, q.Topics)
	if len(refs) == 0 {
		return nil, nil
	}
	return r.verifyCandidates(ctx, release, date, strings.Join(q.Topics, ","), refs, false)
}

const indexSQL = eligibleStatutesSQL + `,
candidates AS (
 SELECT e.*, COUNT(*) OVER (PARTITION BY e.source_id) AS candidate_count FROM eligible e
)
SELECT p.passage_id,v.id,p.content_sha256,p.topic_key,` + excerptSQL + `
FROM candidates c JOIN document_versions v ON v.id=c.version_id
JOIN release_passages p` + joinPassageSQL + `
WHERE c.candidate_count=1 AND COALESCE(OCTET_LENGTH(v.transition_note),0)=0
 AND p.end_byte<=OCTET_LENGTH(v.body) AND p.end_byte-p.start_byte<=?
ORDER BY p.passage_id LIMIT ?`

func (r *Repository) loadIndex(ctx context.Context, release int64, date string) (*lexicalIndex, error) {
	rows, err := r.db.QueryContext(ctx, indexSQL,
		release, date, nationalJurisdiction, date, date, maxExcerptBytes, maxIndexedPassages+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	idx := &lexicalIndex{release: release, date: date}
	for rows.Next() {
		if len(idx.docs) >= maxIndexedPassages {
			return nil, nil
		}
		var d lexicalDoc
		var digest, body []byte
		err = rows.Scan(&d.ref.PassageID, &d.ref.VersionID, &digest, &d.topic, &body)
		if err != nil {
			return nil, err
		}
		if !verifiedExcerpt(0, len(body), body, digest) {
			continue
		}
		copy(d.ref.ContentHash[:], digest)
		d.ref.DocumentType = DocumentStatute
		idx.add(d, string(body))
	}
	return idx, rows.Err()
}

func fuse(keyword string, lists ...[]Citation) []Citation {
	all, lanes := fusionPool(keyword, lists...)
	return adaptive(keyword, all, lanes)
}

func fusionPool(keyword string, lists ...[]Citation) ([]Citation, map[string]int) {
	scores := map[string]float64{}
	lanes := map[string]int{}
	var all []Citation
	for lane, list := range lists {
		weight := 1.0
		if lane == 0 {
			weight = 1.5
		}
		for n, doc := range list {
			if _, ok := scores[doc.ID]; !ok {
				all = append(all, doc)
			}
			lanes[doc.ID]++
			scores[doc.ID] += weight / float64(rankConstant+n+1)
		}
	}
	// Exact phrases are particularly useful for proper names and procedural terms.
	for _, doc := range all {
		if strings.Contains(doc.Excerpt, keyword) {
			scores[doc.ID] += 1.0 / rankConstant
		}
	}
	slices.SortStableFunc(all, func(a, b Citation) int { return cmp.Compare(scores[b.ID], scores[a.ID]) })
	return all, lanes
}

func adaptive(keyword string, all []Citation, lanes map[string]int) []Citation {
	// Preserve paraphrases at the top. Expand for agreement between lanes,
	// literal matches or at least half the strongest lexical overlap.
	keys := terms(keyword)
	overlap := make(map[string]int, len(all))
	best := 0
	for _, doc := range all {
		for term := range terms(doc.Excerpt) {
			if keys[term] > 0 {
				overlap[doc.ID]++
			}
		}
		best = max(best, overlap[doc.ID])
	}
	kept := make([]Citation, 0, MaxSearchResults)
	for i, doc := range all {
		lexical := overlap[doc.ID] >= max(minSharedTerms, (best+1)/2)
		if i < baseResults || lanes[doc.ID] > 1 || lexical || strings.Contains(doc.Excerpt, keyword) {
			kept = append(kept, doc)
		}
		if len(kept) == MaxSearchResults {
			break
		}
	}
	return kept
}
