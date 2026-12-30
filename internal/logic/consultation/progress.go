package consultation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
)

// Only the runner's delivery callback advances these counters. A batch of
// tool calls contributes one observation, even if streaming is retried.
type retrievalCounts struct {
	statutes, cases, pages         int
	lawsRead, casesRead, partsRead int
}

type retrievalProgress struct {
	catalogComplete                bool
	seen                           map[string]bool
	pages                          map[string]bool
	read                           map[string]candidate
	pending                        []candidate
	pendingBytes                   int
	delta                          retrievalCounts
	unread, stalled, statuteRounds int
	statuteHit, searched, local    bool
	lastHint                       string
	exactMisses, lowYield          int
}

const (
	maxEmptySearchRounds = 3
	suggestChangeAfter   = 2
	// Advisory only: at least 3/4 of results were already delivered.
	overlapFactor = 4
	webDocument   = "web"
)

func (p *retrievalProgress) attach(tools []agent.Tool) {
	p.seen = make(map[string]bool)
	p.pages = make(map[string]bool)
	p.read = make(map[string]candidate)
	for i := range tools {
		name := tools[i].Definition.Name
		switch name {
		case listStatutes:
			// Catalog pages describe coverage only. Never count them as evidence.
			prior := tools[i].OnSuccess
			tools[i].OnSuccess = func(raw json.RawMessage) {
				if prior != nil {
					prior(raw)
				}
				var page struct {
					Complete bool `json:"complete_catalog"`
				}
				if json.Unmarshal(raw, &page) == nil && page.Complete {
					p.catalogComplete = true
				}
			}
			continue
		case searchStatutes, lookupStatute, getEvidence, searchCases, "web_search", openPage:
		default:
			continue
		}
		run, delivered := tools[i].Run, tools[i].OnSuccess
		// Reserve runs before OnSuccess. Forecast the next batch without granting
		// citation rights or counting results that might be dropped by prepare.
		tools[i].Run = func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
			raw, err := run(ctx, args)
			if err == nil && len(raw) <= agent.MaxToolPayload {
				// The tool result is JSON embedded in the message's content string.
				encoded, _ := json.Marshal(string(raw))
				p.pendingBytes += len(encoded)
				docs, _ := retrievalItems(name, raw)
				for _, d := range docs {
					if d.Excerpt != "" {
						p.pending = append(p.pending, d)
					}
				}
			}
			return raw, err
		}
		tools[i].OnSuccess = func(raw json.RawMessage) {
			if delivered != nil {
				delivered(raw)
			}
			p.record(name, raw)
		}
	}
}

func retrievalItems(name string, raw json.RawMessage) ([]candidate, []pageHit) {
	switch name {
	case searchCases, "web_search":
		var hits struct {
			Cases []candidate
			Pages []pageHit
		}
		if json.Unmarshal(raw, &hits) == nil {
			return hits.Cases, hits.Pages
		}
	case openPage:
		var page pagePart
		if json.Unmarshal(raw, &page) == nil && page.Excerpt != "" {
			return []candidate{{ID: page.ID, Title: page.Title, DocumentType: webDocument, Excerpt: page.Excerpt}}, nil
		}
	default:
		var docs []candidate
		if json.Unmarshal(raw, &docs) == nil {
			return docs, nil
		}
		var doc candidate
		if json.Unmarshal(raw, &doc) == nil && doc.ID != "" {
			return []candidate{doc}, nil
		}
	}
	return nil, nil
}

func (p *retrievalProgress) record(name string, raw json.RawMessage) {
	p.searched = true
	if name == searchStatutes || name == lookupStatute {
		p.local = true
	}
	docs, pages := retrievalItems(name, raw)
	// Count each delivered search, not just the net growth of a multi-tool
	// batch. Fresh but peripheral candidates can hide repeated empty lookups.
	switch name {
	case lookupStatute:
		if len(docs) == 0 {
			p.exactMisses++
		}
	case searchStatutes:
		fresh := 0
		for _, doc := range docs {
			if !p.seen[doc.ID] {
				fresh++
			}
		}
		if len(docs) > 0 && fresh*overlapFactor <= len(docs) {
			p.lowYield++
		} else {
			p.lowYield = 0
		}
	}
	for _, hit := range pages {
		if !p.pages[hit.ID] {
			p.pages[hit.ID] = true
			p.delta.pages++
		}
	}
	for _, doc := range docs {
		if doc.DocumentType != webDocument && !p.seen[doc.ID] {
			p.seen[doc.ID] = true
			p.unread++
			if doc.DocumentType == corpus.DocumentCase {
				p.delta.cases++
			} else {
				p.delta.statutes++
				p.statuteHit = true
			}
		}
		if _, ok := p.read[doc.ID]; ok || doc.Excerpt == "" {
			continue
		}
		p.read[doc.ID] = doc
		switch doc.DocumentType {
		case webDocument:
			p.delta.partsRead++
		case corpus.DocumentCase:
			p.delta.casesRead++
			p.unread--
		default:
			p.delta.lawsRead++
			p.unread--
		}
	}
}

func (p *retrievalProgress) advance(a *validationAudit) {
	p.pending = nil
	p.pendingBytes = 0
	if !p.searched {
		return
	}
	if p.local {
		p.statuteRounds++
	}
	d := p.delta
	p.stalled++
	if d != (retrievalCounts{}) {
		p.stalled = 0
	}
	p.lastHint = fmt.Sprintf("\n上轮新增法条%d、案例%d、网页%d。新增已读法条%d、已读案例%d、网页正文%d。法条和案例未读%d。", d.statutes, d.cases, d.pages, d.lawsRead, d.casesRead, d.partsRead, p.unread)
	if p.stalled > 0 {
		p.lastHint += fmt.Sprintf("连续%d轮无新增。", p.stalled)
	}
	if a != nil && a.logger != nil {
		a.logger.Info("consultation retrieval progress", "run_id", a.runID, "new_statutes", d.statutes, "new_cases", d.cases, "new_pages", d.pages, "read_statutes", d.lawsRead, "read_cases", d.casesRead, "read_page_parts", d.partsRead, "unread", p.unread, "stalled_rounds", p.stalled, "empty_lookups", p.exactMisses, "overlapping_searches", p.lowYield)
	}
	p.searched, p.local = false, false
	p.delta = retrievalCounts{}
}

// A coverage gap is a reason to distinguish the supported core from
// unresolved details, never a reason to infer that a rule does not exist.
func (p *retrievalProgress) coverageGap() bool {
	return len(p.read) > 0 && (p.exactMisses >= suggestChangeAfter || (p.catalogComplete && (p.exactMisses > 0 || p.lowYield >= suggestChangeAfter)))
}

func (p *retrievalProgress) explorationHint() string {
	if p.lowYield >= suggestChangeAfter {
		return "多次搜索至少四分之三候选重复。优先读已有候选；核心依据已齐就提交，仍有关键缺口可换来源。"
	}
	return ""
}

func (p *retrievalProgress) hint(finalOnly, tight bool) string {
	hint := p.lastHint
	if !finalOnly && hint != "" && p.stalled >= suggestChangeAfter {
		if tight {
			hint += "探索额度紧张，优先考虑澄清或提交。"
		} else {
			hint += "考虑换方向、读未读候选、澄清或提交，避免重复查询。"
		}
	}
	if p.statuteRounds >= maxEmptySearchRounds && !p.statuteHit {
		hint += "法库连续未命中。可先用 guidance 给出实操建议，不推断法律效果。"
	}
	return hint
}

func (p *retrievalProgress) limitEmptySearches(req agent.Request) agent.Request {
	if p.statuteHit || p.statuteRounds < maxEmptySearchRounds {
		return req
	}
	// get_evidence also serves cases, including cases found in a later round.
	keepRead := slices.ContainsFunc(req.Tools, func(d agent.Definition) bool { return d.Name == searchCases })
	req.Tools = slices.DeleteFunc(slices.Clone(req.Tools), func(d agent.Definition) bool {
		return d.Name == searchStatutes || d.Name == lookupStatute || (!keepRead && d.Name == getEvidence)
	})
	return req
}
