package consultation

import (
	"context"
	"encoding/json"
	"strings"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/pkg/officialweb"
)

const searchCases = "search_cases"

type caseLibrary interface {
	SearchCases(context.Context, corpus.Snapshot, string) ([]corpus.Citation, error)
	CaseCount(context.Context, corpus.Snapshot) (int, error)
}

func (s *runState) caseTool(lib caseLibrary) agent.Tool {
	params := object(schema{"query": textParam("围绕争点和事实自拟类案检索词", maxSearchRunes)}, "query")
	return agent.Tool{
		Definition: definition(searchCases, "检索审核案例及官网线索。案例用 get_evidence 取原文，网页用 open_page 阅读。", params),
		Replayable: true,
		Run: func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
			var input struct{ Query string }
			if json.Unmarshal(args, &input) != nil {
				return nil, invalidParam("query", "请提供类案查询词")
			}
			query := strings.TrimSpace(redact(input.Query))
			key := "cases:" + query
			docs, cached := s.byQuery[key]
			var err error
			if !cached {
				docs, err = lib.SearchCases(ctx, s.snapshot, query)
				if err == nil {
					s.byQuery[key] = docs
				}
			}
			matches := []candidate{}
			fresh := 0
			for _, doc := range docs {
				if doc.DocumentType != corpus.DocumentCase {
					continue
				}
				if _, ok := s.byID[doc.ID]; !ok {
					s.byID[doc.ID] = doc
					s.order = append(s.order, doc.ID)
					fresh++
				}
				r := []rune(doc.Excerpt)
				matches = append(matches, candidate{ID: doc.ID, Title: doc.Title, DocumentType: doc.DocumentType, Preview: string(r[:min(len(r), previewRunes)])})
			}
			if step := s.currentActivity(); step != nil {
				step.Hits = HitsFrom(docs)
			}
			links := []pageHit{}
			if s.web != nil {
				for _, link := range corpus.CaseLinks(query) {
					hit := s.addPage(officialweb.Reference{Title: link.Title, URL: link.URL})
					if s.anchors == nil {
						s.anchors = make(map[string]string)
					}
					s.anchors[hit.ID] = link.Title
					links = append(links, hit)
				}
			}
			return json.Marshal(map[string]any{"cases": matches, "new_cases": fresh, "pages": links, "cached": cached, "library_unavailable": err != nil})
		},
	}
}
