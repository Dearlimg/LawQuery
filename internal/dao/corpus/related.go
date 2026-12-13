package corpus

import (
	"context"
	"regexp"
	"slices"
)

type relatedArticle struct{ title, article string }

var ownReference = regexp.MustCompile("本法第([一二三四五六七八九十百千零]+)条")

// Links are lookup hints, not evidence. Every linked article passes the same
// exact version and source checks, only returned excerpts qualify as read.
func linksFor(hits []Citation) []relatedArticle {
	var links []relatedArticle
	if len(hits) > 0 && hits[0].DocumentType == DocumentStatute {
		if m := ownReference.FindStringSubmatch(hits[0].Excerpt); len(m) > 0 {
			links = append(links, relatedArticle{hits[0].Title, articleKey("第" + m[1] + "条")})
		}
	}
	return links
}

func (r *Repository) withRelated(ctx context.Context, s Snapshot, q Query, hits []Citation) []Citation {
	links := linksFor(hits)
	if len(links) == 0 {
		return hits
	}
	var ordered []Citation
	seen := map[string]bool{}
	if len(hits) > 0 {
		ordered = append(ordered, hits[0])
		seen[hits[0].ID] = true
	}
	for _, link := range links {
		match := func(c Citation) bool { return c.Title == link.title && c.Article == link.article }
		var item Citation
		if i := slices.IndexFunc(hits, match); i >= 0 {
			item = hits[i]
		} else {
			refs, err := r.Find(ctx, s, Query{StatuteName: link.title, Article: link.article, ApplicableDate: q.ApplicableDate})
			if err != nil || len(refs) != 1 {
				continue
			}
			item = refs[0]
		}
		if len(q.Topics) > 0 && !slices.Contains(q.Topics, item.Topic) {
			continue
		}
		if !seen[item.ID] {
			ordered = append(ordered, item)
			seen[item.ID] = true
		}
	}
	for _, item := range hits {
		if !seen[item.ID] {
			ordered = append(ordered, item)
		}
	}
	return ordered[:min(len(ordered), MaxSearchResults)]
}
