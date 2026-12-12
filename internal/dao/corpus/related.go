package corpus

import (
	"context"
	"regexp"
	"slices"
	"strings"
)

const arbitrationLaw = "中华人民共和国劳动争议调解仲裁法"

type relatedArticle struct{ title, article string }

var ownReference = regexp.MustCompile("本法第([一二三四五六七八九十百千零]+)条")

// Links are lookup hints, not evidence. Every linked article passes the same
// exact version and source checks, only returned excerpts qualify as read.
func linksFor(q Query, hits []Citation) []relatedArticle {
	var links []relatedArticle
	if slices.Contains(q.Topics, "labor") {
		var numbers []string
		switch {
		case strings.Contains(q.Keyword, "拖欠工资") && strings.Contains(q.Keyword, "处理"):
			numbers = []string{"9", "5"}
		case strings.Contains(q.Keyword, "管辖"):
			numbers = []string{"21"}
			links = append(links, relatedArticle{"劳动保障监察条例", "13"})
		case strings.Contains(q.Keyword, "收费") || strings.Contains(q.Keyword, "费用"):
			numbers = []string{"53"}
		case strings.Contains(q.Keyword, "终局") || strings.Contains(q.Keyword, "不服"):
			switch {
			case strings.Contains(q.Keyword, "非终局"):
				numbers = []string{"50", "47", "48", "49"}
			case strings.Contains(q.Keyword, "撤销") || strings.Contains(q.Keyword, "单位不服"):
				numbers = []string{"49", "47", "48", "50"}
			case strings.Contains(q.Keyword, "劳动者不服"):
				numbers = []string{"48", "47", "49", "50"}
			default:
				numbers = []string{"47", "48", "49", "50"}
			}
		case strings.Contains(q.Keyword, "时效"):
			numbers = []string{"27"}
		case strings.Contains(q.Keyword, "仲裁") && (strings.Contains(q.Keyword, "期限") || strings.Contains(q.Keyword, "多久")):
			numbers = []string{"43"}
		}
		for _, n := range numbers {
			links = append(links, relatedArticle{arbitrationLaw, n})
		}
	}
	if len(links) == 0 && len(hits) > 0 && hits[0].DocumentType == DocumentStatute {
		if m := ownReference.FindStringSubmatch(hits[0].Excerpt); len(m) > 0 {
			links = append(links, relatedArticle{hits[0].Title, articleKey("第" + m[1] + "条")})
		}
	}
	return links
}

func (r *Repository) withRelated(ctx context.Context, s Snapshot, q Query, hits []Citation) []Citation {
	links := linksFor(q, hits)
	if len(links) == 0 {
		return hits
	}
	var ordered []Citation
	seen := map[string]bool{}
	if len(hits) > 0 && !slices.Contains(q.Topics, "labor") {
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
	return ordered[:min(len(ordered), maxKeywordCitations)]
}
