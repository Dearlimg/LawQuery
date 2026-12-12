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
)

const (
	searchStatutes = "search_statutes"
	getEvidence    = "get_evidence"
	submitAnswer   = "submit_answer"

	maxSearchRunes = 80
	maxIssueRunes  = 600
	maxIssues      = 4
	maxCitations   = 6
)

type runState struct {
	source           Corpus
	snapshot         corpus.Snapshot
	byQuery          map[string][]corpus.Citation
	byID             map[string]corpus.Citation
	read             map[string]bool
	order            []string
	mathFacts        map[string]calculationFact
	calculations     map[string]calculation
	emit             *Emitter
	querySeq         int
	topics           []string
	identityFollowup bool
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
	var topicRequired, topicProperty string
	if len(s.topics) > 1 {
		allowed, _ := json.Marshal(s.topics)
		topicRequired = `,"topic"`
		topicProperty = `"topic":{"enum":` + string(allowed) + `},`
	}
	return []agent.Tool{
		{
			Definition: agent.Definition{
				Name:        searchStatutes,
				Description: "从审核快照检索法条、案例和官方问答。查询须写明本轮要解决的问题，用相关历史补齐指代，不含个人信息。历史适用日只填写已知的用户事实。",
				Parameters: json.RawMessage(fmt.Sprintf(
					`{"type":"object","properties":{"query":{"type":"string","minLength":1,"maxLength":%d},"applicable_date":{"type":"string","format":"date","description":"有确切事实时给出 YYYY-MM-DD"}},"required":["query"],"additionalProperties":false}`,
					maxSearchRunes,
				)),
			},
			Run:        s.search,
			Replayable: true,
		},
		{
			Definition: agent.Definition{
				Name: getEvidence, Description: "根据本轮候选资料 ID 读取审核原文和官方来源。",
				Parameters: json.RawMessage(
					`{"type":"object","properties":{"id":{"type":"string","minLength":1}},"required":["id"],"additionalProperties":false}`,
				),
			},
			Run:       s.get,
			OnSuccess: s.markRead,
		},
		{
			Definition: agent.Definition{
				Name:        calculateValues,
				Description: "按本轮可计算事实编号求自然日间隔（按起止顺序）或人民币金额总和。返回来源及口径。",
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
				Name: submitAnswer, Description: "独立提交对用户最新问题的答复，第一句直接作答。answered 的引用必须来自本轮 get_evidence。",
				Parameters: json.RawMessage(fmt.Sprintf(`{
					"type":"object","additionalProperties":false,"required":["issues"],
					"properties":{"issues":{"type":"array","minItems":1,"maxItems":%d,"items":{
						"type":"object","additionalProperties":false,"required":["status","text","citation_ids"%s],
						"properties":{%s"status":{"enum":[%q,%q,%q,%q,%q]},
							"text":{"type":"string","maxLength":%d},
							"citation_ids":{"type":"array","maxItems":%d,"uniqueItems":true,"items":{"type":"string"}},
							"issue_id":{"type":"string","minLength":1,"maxLength":%d},
							"calculation_ids":{"type":"array","maxItems":%d,"uniqueItems":true,"items":{"type":"string"}}}
					}}}
				}`, maxIssues, topicRequired, topicProperty, status.Answered, status.NeedsClarification, status.NeedsReview,
					status.OutOfScope, status.InsufficientEvidence, maxIssueRunes, maxCitations,
					maxIssueIDRunes, maxCalculations)),
			},
			Run: s.submit, Terminal: true,
		},
	}
}

type candidate struct {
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
		topics := s.searchTopics(keyword)
		if len(s.topics) == 0 || len(topics) > 0 {
			found, err := s.source.Find(ctx, s.snapshot, corpus.Query{
				Keyword: keyword, ApplicableDate: input.ApplicableDate, Topics: topics,
			})
			if err != nil {
				return nil, agent.Rejection{Code: status.CorpusUnavailable}
			}
			for _, hit := range found {
				if s.identityFollowup && !strings.Contains(hit.Excerpt, "身份证") {
					continue
				}
				matches = append(matches, hit)
				if len(matches) == maxCitations {
					break
				}
			}
		}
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
		candidates = append(candidates, candidate{
			ID: source.ID, Title: source.Title, Article: source.Article, DocumentType: source.DocumentType, Topic: source.Topic,
		})
	}
	if queryID != "" {
		s.emit.RetrievalSummary(queryID, HitsFrom(matches), time.Since(started))
	}
	return json.Marshal(candidates)
}

func (s *runState) searchTopics(keyword string) []string {
	topics := corpus.SearchTopics(keyword)
	if len(s.topics) == 0 {
		return topics
	}
	if len(topics) == 0 {
		return s.topics
	}
	return slices.DeleteFunc(topics, func(topic string) bool {
		return !slices.Contains(s.topics, topic)
	})
}

func (s *runState) get(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var input struct{ ID string }
	if err := json.Unmarshal(args, &input); err != nil {
		return nil, agent.Rejection{Code: status.InvalidArguments}
	}
	evidence, ok := s.byID[input.ID]
	if !ok {
		return nil, agent.Rejection{Code: status.InvalidCitation}
	}
	return json.Marshal(evidence)
}

func (s *runState) markRead(result json.RawMessage) {
	var evidence struct{ ID string }
	if json.Unmarshal(result, &evidence) == nil && evidence.ID != "" {
		s.read[evidence.ID] = true
	}
}

type submittedAnswer struct {
	Issues []Issue `json:"issues"`
}

func (s *runState) submit(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var input struct {
		Issues []struct {
			Issue
			IssueID        string   `json:"issue_id"`
			CalculationIDs []string `json:"calculation_ids"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(args, &input); err != nil || len(input.Issues) == 0 {
		return nil, agent.Rejection{Code: status.InvalidArguments}
	}
	answer := submittedAnswer{Issues: make([]Issue, 0, len(input.Issues))}
	issueIDs := make(map[string]bool)
	covered := make(map[string]bool)
	for _, submitted := range input.Issues {
		item := submitted.Issue
		if len(s.topics) > 1 {
			if !slices.Contains(s.topics, submitted.Topic) {
				return nil, agent.Rejection{Code: status.InvalidArguments}
			}
			covered[submitted.Topic] = true
		}
		if submitted.IssueID != "" {
			if issueIDs[submitted.IssueID] {
				return nil, agent.Rejection{Code: status.InvalidArguments}
			}
			issueIDs[submitted.IssueID] = true
		}
		hasStatute := false
		if item.Status != status.Answered {
			item.CitationIDs = []string{}
		}
		for _, id := range item.CitationIDs {
			if !s.read[id] {
				return nil, agent.Rejection{
					Code: status.InvalidCitation,
					Hint: "请先用 get_evidence 读取本轮候选，或将缺证据的争点标为 insufficient_evidence。",
				}
			}
			if item.Topic != "" && s.byID[id].Topic != item.Topic {
				return nil, agent.Rejection{
					Code: status.InvalidCitation,
					Hint: "引用与争点主题不符。按候选 topic 分开引用，缺少对应依据时提交 insufficient_evidence。",
				}
			}
			hasStatute = hasStatute || s.byID[id].DocumentType == corpus.DocumentStatute
		}
		item.Text = redact(strings.TrimSpace(item.Text))
		switch item.Status {
		case status.Answered:
			if !hasStatute {
				return nil, agent.Rejection{
					Code: status.InvalidCitation,
					Hint: "answered 需要本轮已读的直接相关法条，案例和问答仅作辅助。",
				}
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
			item.Text = "当前审核资料不足以支持这一争点的结论。"
		case status.OutOfScope:
			item.Text = "这一争点超出当前支持的劳动争议和民事合同范围。"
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
	if len(s.topics) > 1 && len(covered) != len(s.topics) {
		return nil, agent.Rejection{
			Code: status.InvalidArguments,
			Hint: "请分别提交以下主题的处理结果，缺证据的主题也要给出状态：" + strings.Join(s.topics, "、"),
		}
	}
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
