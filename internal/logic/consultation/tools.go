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
	audit                     *validationAudit
	semanticReview            bool
	target                    *reviewClaim
	rephrasing, retriedAnswer bool
	partial                   []Issue
	firstTool                 bool
	web                       *officialweb.Client
	links                     []officialweb.Reference
	question, regionContext   string
	webCalls                  int
	source                    Corpus
	snapshot                  corpus.Snapshot
	byQuery                   map[string][]corpus.Citation
	byID                      map[string]corpus.Citation
	read                      map[string]bool
	order                     []string
	mathFacts                 map[string]calculationFact
	calculations              map[string]calculation
	emit                      *Emitter
	querySeq                  int
	topics                    []string
	identityFollowup          bool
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
	description := "只答最新问题。一个 issue 只写一个完整结论，尽量控制在两句话内，保留条件及例外。只引用本轮已读原文。不能穷举无关字段或把部分依据说成全部要求。"
	if materialFollowup.MatchString(s.question) {
		description += "追问时聚焦上轮最主要的两种途径，每段约80字。问证件就明确说出需填写的证件号码类型，其他字段省略。未核实要求必须单列 materials 缺口，answered 只描述原文明确要求的事项，不评论没有规定什么，也不要在括号中加推论。"
	}
	var topicRequired, topicProperty string
	if len(s.topics) > 1 {
		allowed, _ := json.Marshal(s.topics)
		topicRequired = `,"topic"`
		topicProperty = `"topic":{"enum":` + string(allowed) + `},`
	}
	tools := []agent.Tool{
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
			OnSuccess:  s.markExcerpts,
			Replayable: true,
			Compact:    compactSources,
		},
		{
			Definition: agent.Definition{
				Name: getEvidence, Description: "按重要性用 ids 批量读取，过长时只返回前几条完整原文，缺少的按需补读。单条可用 id。两者只选一个。",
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
				Name: submitAnswer, Description: description,
				Parameters: json.RawMessage(fmt.Sprintf(`{
					"type":"object","additionalProperties":false,"required":["issues"],
					"properties":{"issues":{"type":"array","minItems":1,"maxItems":%d,"items":{
						"type":"object","additionalProperties":false,"required":["status","text","citation_ids"%s],
						"properties":{%s"status":{"enum":[%q,%q,%q,%q,%q]},
							"text":{"type":"string","maxLength":%d},
                            "gap":{"enum":["other_costs","inspection_fee","court_fee","legal_aid","materials","trial_time","duration","location","procedure","law"]},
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
	if s.processingTime() && !includes(s.question, "终局", "不服") && !includes(keyword, "一审", "二审", "民事诉讼法", "法院审限") {
		keyword = "劳动仲裁审理期限 结案 延长"
	}
	if focus := s.focus(); focus != "" && !strings.Contains(keyword, focus) && len([]rune(keyword)) <= maxSearchRunes-5 {
		keyword += " 劳动" + focus
	}
	queryKey := input.ApplicableDate + "\n" + keyword
	wageOverview := s.focus() == "" && includes(s.question, "拖欠工资", "欠薪") &&
		includes(s.question, "怎么办", "怎么处理", "如何处理")
	if wageOverview && len(s.byQuery) == 0 && len([]rune(keyword)) < maxSearchRunes-8 {
		keyword += " 拖欠工资处理"
	}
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
		var excerpt, preview string
		if s.anchor(source) {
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

func (s *runState) searchTopics(keyword string) []string {
	if slices.Equal(s.topics, []string{"injury"}) {
		return s.topics
	}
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
		if item.Topic != "" && s.byID[id].Topic != item.Topic {
			return "引用与争点主题不符。"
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
	hint := problem + "仅用直接支持结论的同主题已读法条，缺依据的争点填 insufficient_evidence。"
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
	covered := make(map[string]bool)
	for index, submitted := range input.Issues {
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
			if !s.semanticReview {
				if gap := s.unsupported(item); gap != "" {
					if gap == "unrelated" {
						if len(s.topics) <= 1 {
							continue
						}
						return nil, agent.Rejection{Code: status.InvalidArguments, Hint: "请删除历史事项，只答当前问题。"}
					}
					item.Status = status.InsufficientEvidence
					item.Text = s.missing(gap)
					item.CitationIDs = []string{}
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
			item.Text = s.missing(submitted.Gap)
		case status.OutOfScope:
			item.Text = "当前服务仅提供中国大陆法律信息。"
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
	if problem != "" {
		// Retry the entire submission first. Only independently validated issues
		// can survive a failed correction, never text from the invalid issue.
		s.cleanAnswer(&answer)
		if overallStatus(answer.Issues) == status.Answered {
			s.partial = answer.Issues
		}
		return nil, s.correction(problem)
	}
	if !s.retriedAnswer && len(s.topics) > 0 && !slices.ContainsFunc(answer.Issues, func(i Issue) bool {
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
			return nil, agent.Rejection{Code: status.InvalidArguments, Hint: "只有预览，尚未读取法条。请用 get_evidence 查阅直接相关候选。没有匹配的条文时保留依据不足。"}
		}
	}
	if !s.semanticReview && s.focus() == "费用" && len(answer.Issues) < maxIssues {
		for _, id := range s.order {
			doc := s.byID[id]
			if s.read[id] && s.anchor(doc) && doc.Article == "53" && strings.Contains(doc.Excerpt, "劳动争议仲裁不收费。") &&
				!slices.ContainsFunc(answer.Issues, func(i Issue) bool { return slices.Contains(i.CitationIDs, id) }) {
				answer.Issues = append([]Issue{{Status: status.Answered, Text: "申请劳动争议仲裁不收费。", CitationIDs: []string{id}}}, answer.Issues...)
				break
			}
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
