package consultation

import (
	"context"
	"encoding/json"
	"slices"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

const listStatutes = "list_statutes"

type statuteCatalog interface {
	Catalog(context.Context, corpus.Snapshot, int) ([]corpus.Coverage, error)
}

func (s *runState) catalogTool(source statuteCatalog) agent.Tool {
	params := object(schema{
		"offset": schema{"type": "integer", "description": "首批省略，翻页传 next_offset", "minimum": 0, "maximum": 1000000},
	})
	return agent.Tool{
		Definition: definition(listStatutes, "查看当前快照的法名、条数和案例文档数，目录本身不能作依据。", params),
		Replayable: true,
		Run: func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			var in struct {
				Offset int `json:"offset"`
			}
			if json.Unmarshal(raw, &in) != nil {
				return nil, invalidParam("offset", "offset 请传非负整数。")
			}
			docs, err := source.Catalog(ctx, s.snapshot, in.Offset)
			if err != nil {
				return nil, agent.Rejection{Code: status.CorpusUnavailable}
			}
			page := map[string]any{"verified_on": s.snapshot.VerifiedOn, "complete_catalog": false}
			if lib, ok := source.(caseLibrary); ok {
				if n, err := lib.CaseCount(ctx, s.snapshot); err == nil {
					page["case_documents"] = n
				}
			}
			next := in.Offset
			page["statutes"] = []corpus.Coverage{}
			for i := range docs[:min(len(docs), corpus.CatalogPageSize)] {
				page["statutes"] = docs[:i+1]
				data, _ := json.Marshal(page)
				if len(data) > agent.MaxToolPayload-64 {
					page["statutes"] = docs[:i]
					break
				}
				next++
			}
			if next-in.Offset < len(docs) {
				page["next_offset"] = next
			} else if in.Offset == 0 {
				page["complete_catalog"] = true
				// Exact title comparison, not a ruling on aliases or historical versions.
				if missing := s.unmatchedTitles(docs); len(missing) > 0 {
					page["empty_lookups_without_title_match"] = missing
					if raw, _ := json.Marshal(page); len(raw) > agent.MaxToolPayload {
						delete(page, "empty_lookups_without_title_match")
					}
				}
			}
			return json.Marshal(page)
		},
	}
}

func (s *runState) unmatchedTitles(docs []corpus.Coverage) []string {
	var missing []string
	for key, matches := range s.byQuery {
		if len(matches) > 0 {
			continue
		}
		var q corpus.Query
		if json.Unmarshal([]byte(key), &q) != nil || q.StatuteName == "" || q.Article == "" || (q.ApplicableDate != "" && q.ApplicableDate != s.snapshot.VerifiedOn) {
			continue
		}
		if !slices.ContainsFunc(docs, func(doc corpus.Coverage) bool { return doc.Title == q.StatuteName }) {
			missing = append(missing, redact(q.StatuteName))
		}
	}
	slices.Sort(missing)
	return slices.Compact(missing)
}
