package consultation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/officialweb"
)

const (
	searchStatutes = "search_statutes"
	getEvidence    = "get_evidence"
	submitAnswer   = "submit_answer"

	maxSearchRunes = 80
	previewRunes   = 60
	maxIssueRunes  = 600
	maxIssues      = 6
	maxCitations   = corpus.MaxSearchResults
)

type runState struct {
	audit *validationAudit

	target                  *reviewClaim
	retriedAnswer           bool
	partial                 []Issue
	firstTool               bool
	web                     *officialweb.Client
	links                   []officialweb.Reference
	question, regionContext string
	webCalls                int
	source                  Corpus
	snapshot                corpus.Snapshot
	byQuery                 map[string][]corpus.Citation
	byID                    map[string]corpus.Citation
	read                    map[string]bool
	order                   []string
	mathFacts               map[string]calculationFact
	calculations            map[string]calculation
	emit                    *Emitter
	querySeq                int
}

func newRunState(source Corpus, snapshot corpus.Snapshot, emit ...*Emitter) *runState {
	var sink *Emitter
	if len(emit) > 0 {
		sink = emit[0]
	}
	return &runState{
		source: source, snapshot: snapshot, byQuery: make(map[string][]corpus.Citation),
		byID: make(map[string]corpus.Citation), read: make(map[string]bool), order: []string{},
		mathFacts: make(map[string]calculationFact), calculations: make(map[string]calculation),
		emit: sink,
	}
}

func (s *runState) tools() []agent.Tool {

	tools := []agent.Tool{
		{
			Definition: agent.Definition{
				Name:        searchStatutes,
				Description: searchDescription,
				Parameters: json.RawMessage(fmt.Sprintf(
					`{"type":"object","properties":{"query":{"type":"string","minLength":1,"maxLength":%d},"applicable_date":{"type":"string","format":"date","description":"有确切事实时给出 YYYY-MM-DD"}},"required":["query"],"additionalProperties":false}`,
					maxSearchRunes,
				)),
			},
			Run:        s.search,
			OnSuccess:  s.markExcerpts,
			Replayable: true,
			Compact:    compactSources,
		},
		{
			Definition: agent.Definition{
				Name: getEvidence, Description: readDescription,
				Parameters: json.RawMessage(fmt.Sprintf(
					`{"type":"object","properties":{"id":{"type":"string","minLength":1},"ids":{"type":"array","minItems":1,"maxItems":%d,"items":{"type":"string"},"uniqueItems":true}},"additionalProperties":false}`, maxCitations,
				)),
			},
			Run:       s.get,
			OnSuccess: s.markRead,
			Compact:   compactSources,
		},
		{
			Definition: agent.Definition{
				Name:        calculateValues,
				Description: calculateDescription,
				Parameters: json.RawMessage(fmt.Sprintf(`{
					"type":"object","additionalProperties":false,"required":["issue_id","operation","fact_ids"],
					"properties":{"issue_id":{"type":"string","minLength":1,"maxLength":%d},
						"operation":{"enum":[%q,%q]},"fact_ids":{"type":"array","minItems":2,"maxItems":%d,
						"uniqueItems":true,"items":{"type":"string"}}}}`,
					maxIssueIDRunes, calendarDays, sumAmounts, maxMathFacts)),
			},
			Run: s.calculate,
		},
		{
			Definition: agent.Definition{
				Name: submitAnswer, Description: submitDescription,
				Parameters: json.RawMessage(fmt.Sprintf(`{
					"type":"object","additionalProperties":false,"required":["issues"],
					"properties":{"issues":{"type":"array","minItems":1,"maxItems":%d,"items":{
						"type":"object","additionalProperties":false,"required":["status","text","citation_ids"],
						"properties":{"topic":{"enum":["labor","injury","rental","contract","family","inheritance","property","personality","civil_general","tort"]},"status":{"enum":[%q,%q,%q,%q,%q]},
							"text":{"type":"string","maxLength":%d},
                            "gap":{"enum":["other_costs","inspection_fee","court_fee","legal_aid","materials","trial_time","duration","location","procedure","law"]},
							"citation_ids":{"type":"array","maxItems":%d,"uniqueItems":true,"items":{"type":"string"}},
							"issue_id":{"type":"string","minLength":1,"maxLength":%d},
							"calculation_ids":{"type":"array","maxItems":%d,"uniqueItems":true,"items":{"type":"string"}}}
					}}}
				}`, maxIssues, status.Answered, status.NeedsClarification, status.NeedsReview,
					status.OutOfScope, status.InsufficientEvidence, maxIssueRunes, maxCitations,
					maxIssueIDRunes, maxCalculations)),
			},
			Run: s.submit, Terminal: true,
		},
	}
	if s.web != nil {
		tools = append(tools, s.webTool())
	}
	return tools
}

type candidate struct {
	Preview      string `json:"preview,omitempty"`
	Excerpt      string `json:"excerpt,omitempty"`
	Topic        string `json:"topic,omitempty"`
	ID           string `json:"id"`
	Title        string `json:"title"`
	Article      string `json:"article"`
	DocumentType string `json:"document_type"`
}

func (s *runState) search(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	var input struct {
		Query          string `json:"query"`
		ApplicableDate string `json:"applicable_date"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return nil, agent.Rejection{Code: status.InvalidArguments}
	}
	keyword := strings.TrimSpace(redact(input.Query))
	if !validText(keyword, maxSearchRunes) || !validDate(input.ApplicableDate) {
		return nil, agent.Rejection{Code: status.InvalidArguments}
	}
	queryKey := input.ApplicableDate + "\n" + keyword
	started := time.Now()
	queryID := ""
	if s.emit != nil && s.emit.Enabled() {
		s.querySeq++
		queryID = "q-" + strconv.Itoa(s.querySeq)
		s.emit.RetrievalStart(queryID, keyword)
	}
	matches, exists := s.byQuery[queryKey]
	if !exists && s.snapshot.ID != "" {

		found, err := s.source.Find(ctx, s.snapshot, corpus.Query{
			Keyword: keyword, ApplicableDate: input.ApplicableDate,
		})
		if err != nil {
			return nil, agent.Rejection{Code: status.CorpusUnavailable}
		}
		matches = found[:min(len(found), maxCitations)]
		s.byQuery[queryKey] = matches
	}

	candidates := make([]candidate, 0, len(matches))
	for _, source := range matches {
		if _, prior := s.byID[source.ID]; !prior {
			s.byID[source.ID] = source
			s.order = append(s.order, source.ID)
			if s.emit != nil && s.emit.Enabled() {
				s.emit.SourceDocument(HitsFrom([]corpus.Citation{source})[0])
			}
		}
		var excerpt, preview string
		// Deliver short top results in full, independent of subject or article.
		const inlineResults, inlineRunes = 2, 300
		if len(candidates) < inlineResults && source.DocumentType == corpus.DocumentStatute && len([]rune(source.Excerpt)) <= inlineRunes {
			excerpt = source.Excerpt
		} else {
			content := []rune(source.Excerpt)
			preview = string(content[:min(len(content), previewRunes)])
		}
		candidates = append(candidates, candidate{Excerpt: excerpt, Preview: preview,
			ID: source.ID, Title: source.Title, Article: source.Article, DocumentType: source.DocumentType, Topic: source.Topic,
		})
	}
	if queryID != "" {
		s.emit.RetrievalSummary(queryID, HitsFrom(matches), time.Since(started))
	}
	return json.Marshal(candidates)
}

// Keep audit metadata in byID for the client. The model needs topic, identity
// and the complete text, not URLs, version identifiers or byte offsets.
func modelEvidence(doc corpus.Citation) candidate {
	return candidate{
		ID: doc.ID, Title: doc.Title, Article: doc.Article, Topic: doc.Topic,
		DocumentType: doc.DocumentType, Excerpt: doc.Excerpt,
	}
}

func (s *runState) get(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var input struct {
		ID  string
		IDs []string
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return nil, agent.Rejection{Code: status.InvalidArguments}
	}
	if len(input.IDs) > 0 {
		if input.ID != "" || len(input.IDs) > maxCitations {
			return nil, agent.Rejection{Code: status.InvalidArguments}
		}
		docs := make([]json.RawMessage, 0, len(input.IDs))
		size := 2 // JSON array delimiters
		for _, id := range input.IDs {
			doc, exists := s.byID[id]
			if !exists {
				return nil, agent.Rejection{Code: status.InvalidCitation}
			}
			raw, err := json.Marshal(modelEvidence(doc))
			if err != nil {
				return nil, err
			}
			if len(docs) > 0 {
				size++ // separator
			}
			size += len(raw)
			if size <= agent.MaxToolPayload || len(docs) == 0 {
				docs = append(docs, raw)
			}
		}
		return json.Marshal(docs)
	}
	evidence, ok := s.byID[input.ID]
	if !ok {
		return nil, agent.Rejection{Code: status.InvalidCitation}
	}
	return json.Marshal(modelEvidence(evidence))
}

func (s *runState) markRead(result json.RawMessage) {
	var batch []struct{ ID string }
	if json.Unmarshal(result, &batch) == nil {
		for _, doc := range batch {
			s.read[doc.ID] = true
		}
		return
	}
	var evidence struct{ ID string }
	if json.Unmarshal(result, &evidence) == nil && evidence.ID != "" {
		s.read[evidence.ID] = true
	}
}

type submittedAnswer struct {
	Issues []Issue `json:"issues"`
}

func (s *runState) citationProblem(item Issue) string {
	hasStatute := false
	for _, id := range item.CitationIDs {
		if !s.read[id] {
			return "引用未读或不存在。"
		}
		hasStatute = hasStatute || s.byID[id].DocumentType == corpus.DocumentStatute
	}
	if !hasStatute {
		return "answered 需要直接相关的已读法条。"
	}
	return ""
}

func (s *runState) correction(problem string) agent.Rejection {
	ids := []string{}
	for _, id := range s.order {
		doc := s.byID[id]
		if s.read[id] && doc.DocumentType == corpus.DocumentStatute {
			ids = append(ids, doc.Topic+"/"+id)
		}
	}
	hint := problem + "仅用直接支持结论的已读法条，缺依据的争点填 insufficient_evidence。"
	if len(ids) > 0 {
		hint += "请直接重新提交。已读 topic/id：" + strings.Join(ids, "、")
	} else {
		hint += "请先用 get_evidence 读取相关候选。"
	}
	return agent.Rejection{Code: status.InvalidCitation, Hint: hint}
}

func (s *runState) submit(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var input struct {
		Issues []struct {
			Issue
			Gap            string   `json:"gap"`
			IssueID        string   `json:"issue_id"`
			CalculationIDs []string `json:"calculation_ids"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(args, &input); err != nil || len(input.Issues) == 0 || len(input.Issues) > maxIssues {
		return nil, agent.Rejection{Code: status.InvalidArguments}
	}
	s.partial = []Issue{}

	var problem string
	answer := submittedAnswer{Issues: make([]Issue, 0, len(input.Issues))}
	issueIDs := make(map[string]bool)

	for index, submitted := range input.Issues {
		item := submitted.Issue
		if submitted.IssueID != "" {
			if issueIDs[submitted.IssueID] {
				return nil, agent.Rejection{Code: status.InvalidArguments}
			}
			issueIDs[submitted.IssueID] = true
		}
		if item.Status != status.Answered {
			item.CitationIDs = []string{}
		}
		if len(item.CitationIDs) > maxCitations {
			return nil, agent.Rejection{Code: status.InvalidArguments}
		}
		item.Text = redact(strings.TrimSpace(item.Text))
		switch item.Status {
		case status.Answered:
			if reason := s.citationProblem(item); reason != "" {
				s.audit.record(index, "citation_invalid", 0)
				problem = reason
				answer.Issues = append(answer.Issues, Issue{
					Topic: item.Topic, Status: status.InsufficientEvidence, CitationIDs: []string{},
					Text: "这一部分的引用未通过核对，暂时无法确认。",
				})
				continue
			}
			if !validText(item.Text, maxIssueRunes) {
				return nil, agent.Rejection{Code: status.InvalidArguments}
			}
		case status.NeedsClarification:
			if !validText(item.Text, maxIssueRunes) {
				return nil, agent.Rejection{Code: status.InvalidArguments}
			}
		case status.NeedsReview:
			item.Text = "当前资料不足以核对适用条件或版本，需要进一步核实。"
		case status.InsufficientEvidence:
			item.Text = s.missing(submitted.Gap)
		case status.OutOfScope:
			if !validText(item.Text, maxIssueRunes) {
				item.Text = "当前服务仅提供中国大陆法律信息。"
			}
		default:
			return nil, agent.Rejection{Code: status.InvalidArguments}
		}
		for _, id := range submitted.CalculationIDs {
			computed, exists := s.calculations[id]
			if !exists || computed.IssueID != submitted.IssueID || item.Status != status.Answered {
				return nil, agent.Rejection{Code: status.InvalidArguments}
			}
			item.Text += "\n\n" + computed.display()
		}
		answer.Issues = append(answer.Issues, item)
	}
	if problem != "" {
		// Retry the entire submission first. Only independently validated issues
		// can survive a failed correction, never text from the invalid issue.
		s.cleanAnswer(&answer)
		if overallStatus(answer.Issues) == status.Answered {
			s.partial = answer.Issues
		}
		return nil, s.correction(problem)
	}
	if !s.retriedAnswer && !slices.ContainsFunc(answer.Issues, func(i Issue) bool {
		return i.Status != status.InsufficientEvidence
	}) {
		switch {
		case s.firstTool:
			s.retriedAnswer = true
			return nil, agent.Rejection{Code: status.InvalidArguments, Hint: "本轮尚未检索。请先检索核心问题并读取相关原文，再判断是否缺少依据。"}
		case len(s.read) == 0 && slices.ContainsFunc(s.order, func(id string) bool {
			return s.byID[id].DocumentType == corpus.DocumentStatute
		}):
			s.retriedAnswer = true
			return nil, agent.Rejection{Code: status.InvalidArguments, Hint: "只有预览，尚未读取法条。请用 get_evidence 查阅直接相关候选。没有匹配的条文时说明下一步可补充的事实。"}
		}
	}
	if !s.retriedAnswer && len(s.read) > 0 && !slices.ContainsFunc(answer.Issues, func(i Issue) bool {
		return i.Status != status.InsufficientEvidence && i.Status != status.NeedsClarification
	}) {
		s.retriedAnswer = true
		return nil, agent.Rejection{Code: status.InvalidArguments, Hint: "已有相关原文时先回答能确定的部分，不要只追问。请重新核对已读法条，用短句回答原问题。删除无依据的附加条件，只保留可引用的结论。确实缺依据时只提交原问题对应的缺口。"}
	}
	s.cleanAnswer(&answer)
	return json.Marshal(answer)
}

func (s *runState) evidence() []corpus.Citation {
	found := make([]corpus.Citation, 0, min(len(s.order), maxCitations))
	for _, id := range s.order[:min(len(s.order), maxCitations)] {
		found = append(found, s.byID[id])
	}
	return found
}

func (s *runState) cited(issues []Issue) []corpus.Citation {
	found := []corpus.Citation{}
	seen := make(map[string]bool)
	for _, issue := range issues {
		for _, id := range issue.CitationIDs {
			if !seen[id] {
				found = append(found, s.byID[id])
				seen[id] = true
			}
		}
	}
	return found
}

// Preserve source identities when reclaiming space. A preview never becomes
// a read just because it was included in the index.
func compactSources(raw json.RawMessage) string {
	var docs []candidate
	if json.Unmarshal(raw, &docs) != nil {
		var doc candidate
		if json.Unmarshal(raw, &doc) != nil {
			return string(raw)
		}
		docs = []candidate{doc}
	}
	index := struct {
		Compacted bool              `json:"compacted"`
		Sources   map[string]string `json:"sources"`
		Read      []string          `json:"read_ids,omitempty"`
	}{Compacted: true, Sources: make(map[string]string)}
	for _, doc := range docs {
		index.Sources[doc.ID] = doc.Title + " " + doc.Article
		if doc.Excerpt != "" {
			index.Read = append(index.Read, doc.ID)
		}
	}
	data, _ := json.Marshal(index)
	return string(data)
}

func (s *runState) markExcerpts(raw json.RawMessage) {
	var hits []candidate
	if json.Unmarshal(raw, &hits) != nil {
		return
	}
	for _, h := range hits {
		if h.Excerpt != "" && h.Excerpt == s.byID[h.ID].Excerpt {
			s.read[h.ID] = true
		}
	}
}
