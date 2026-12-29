package consultation

import (
	"context"
	"encoding/json"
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
	previewRunes   = 60
	maxIssueRunes  = 600
	maxIssues      = 6
	maxCitations   = corpus.MaxSearchResults
)

type runState struct {
	signedIn bool
	process  Process
	audit    *validationAudit
	feedback *answerFeedback

	answerRule string
	partial    []Issue
	webSession
	question     string
	source       Corpus
	snapshot     corpus.Snapshot
	byQuery      map[string][]corpus.Citation
	byID         map[string]corpus.Citation
	read         map[string]bool
	order        []string
	mathFacts    map[string]calculationFact
	calculations map[string]calculation
	emit         *Emitter
	querySeq     int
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
			Definition: definition(searchStatutes, searchDescription, searchSchema()),
			Run:        s.search, OnSuccess: s.markExcerpts, Replayable: true, Compact: compactSources,
		},
		{
			Definition: definition(lookupStatute, "按法规名和条号精查本轮快照，未命中不代表条文不存在。", lookupSchema()),
			Run:        s.lookupStatute, OnSuccess: s.markExcerpts, Replayable: true, Compact: compactSources,
		},
		{
			Definition: definition(getEvidence, readDescription, readSchema()),
			Run:        s.get, OnSuccess: s.markRead, Compact: compactSources,
		},
		{
			Definition: definition(submitAnswer, submitDescription, answerSchema(s.signedIn, s.feedback != nil)),
			Run:        s.submit, Terminal: true,
		},
	}
	if s.feedback != nil {
		submit := &tools[len(tools)-1]
		submit.Check = s.feedback.submit
		preview := *submit
		preview.Terminal = false
		preview.Definition.Name = "review_answer"
		preview.Definition.Description = "可选预审完整候选答复，返回分项反馈，不发布。单独调用。通过后仍须 submit_answer。"
		preview.Check = s.feedback.preview
		preview.Run = func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
			if s.feedback.submitted {
				return nil, s.invalidAnswer("preview_repeated", "issues", "仅初稿可预审，修订请直接提交。")
			}
			return s.prepareAnswer(raw, false)
		}
		tools = append(tools, preview)
	}
	if source, ok := s.source.(statuteCatalog); ok {
		tools = append(tools, s.catalogTool(source))
	}
	if len(s.mathFacts) >= 2 {
		tools = append(tools, agent.Tool{
			Definition: definition(calculateValues, calculateDescription, calculationSchema()),
			Run:        s.calculate,
		})
	}
	if lib, ok := s.source.(caseLibrary); ok {
		tools = append(tools, s.caseTool(lib))
	}
	if s.web != nil {
		tools = append(tools, s.webTools()...)
	}
	return tools
}

type candidate struct {
	Seen         bool   `json:"seen,omitempty"`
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
	if !validDate(input.ApplicableDate) {
		return nil, invalidParam("applicable_date", "applicable_date 应为真实日期 YYYY-MM-DD。")
	}
	if !validText(keyword, maxSearchRunes) {
		return nil, agent.Rejection{Code: status.InvalidArguments}
	}
	return s.find(ctx, corpus.Query{Keyword: keyword, ApplicableDate: input.ApplicableDate})
}

func (s *runState) lookupStatute(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	var input struct {
		Name    string `json:"name"`
		Article string `json:"article"`
		Date    string `json:"applicable_date"`
	}
	if json.Unmarshal(args, &input) != nil || !validDate(input.Date) {
		return nil, invalidParam("applicable_date", "applicable_date 必须是有效日期。")
	}
	if !corpus.ValidArticle(input.Article) {
		return nil, invalidParam("article", "article 请用第十二条或 12。")
	}
	return s.find(ctx, corpus.Query{
		StatuteName: strings.TrimSpace(input.Name), Article: input.Article, ApplicableDate: input.Date,
	})
}

func (s *runState) find(ctx context.Context, query corpus.Query) (json.RawMessage, error) {
	keyword := query.Keyword
	if query.StatuteName != "" {
		keyword = redact(query.StatuteName + " " + query.Article)
	}
	// Scope the cache to the pinned run and the complete search parameters.
	cacheQuery := query
	if key := corpus.ArticleKey(query.Article); key != "" {
		cacheQuery.Article = key
	}
	key, err := json.Marshal(cacheQuery)
	if err != nil {
		return nil, agent.Rejection{Code: status.InvalidArguments}
	}
	queryKey := string(key)
	started := time.Now()
	queryID := ""
	if s.emit != nil && s.emit.Enabled() {
		s.querySeq++
		queryID = "q-" + strconv.Itoa(s.querySeq)
		s.emit.RetrievalStart(queryID, keyword)
	}
	matches, exists := s.byQuery[queryKey]
	if !exists && s.snapshot.ID != "" {

		found, err := s.source.Find(ctx, s.snapshot, query)
		if err != nil {
			return nil, agent.Rejection{Code: status.CorpusUnavailable}
		}
		matches = found[:min(len(found), maxCitations)]
		s.byQuery[queryKey] = matches
	}

	candidates := make([]candidate, 0, len(matches))
	for _, source := range matches {
		_, prior := s.byID[source.ID]
		if !prior {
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
		candidates = append(candidates, candidate{Seen: prior, Excerpt: excerpt, Preview: preview,
			ID: source.ID, Title: source.Title, Article: source.Article, DocumentType: source.DocumentType, Topic: source.Topic,
		})
	}
	if queryID != "" {
		s.emit.RetrievalSummary(queryID, HitsFrom(matches), time.Since(started))
	}
	if step := s.currentActivity(); step != nil {
		step.Hits = HitsFrom(matches)
		if exists {
			step.Summary = "复用本轮检索结果"
		}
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
	if (input.ID == "") == (len(input.IDs) == 0) {
		return nil, invalidParam("id", "id 与 ids 必须且只能选一个。")
	}
	if len(input.IDs) > 0 {
		if input.ID != "" || len(input.IDs) > maxCitations {
			return nil, agent.Rejection{Code: status.InvalidArguments}
		}
		docs := make([]json.RawMessage, 0, len(input.IDs))
		delivered := make([]corpus.Citation, 0, len(input.IDs))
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
				delivered = append(delivered, doc)
			}
		}
		if step := s.currentActivity(); step != nil {
			step.Hits = HitsFrom(delivered)
		}
		return json.Marshal(docs)
	}
	evidence, ok := s.byID[input.ID]
	if !ok {
		return nil, agent.Rejection{Code: status.InvalidCitation}
	}
	if step := s.currentActivity(); step != nil {
		step.Hits = HitsFrom([]corpus.Citation{evidence})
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
	MemorySuggestion *MemorySuggestion `json:"memory_suggestion,omitempty"`
	Note             string            `json:"note,omitempty"`
	Issues           []Issue           `json:"issues"`
}

func (s *runState) citationProblems(index int, item Issue) []string {
	path := "issues[" + strconv.Itoa(index) + "].citation_ids"
	problems := []string{}
	hasStatute := false
	for i, id := range item.CitationIDs {
		key := path + "[" + strconv.Itoa(i) + "]"
		doc, exists := s.byID[id]
		switch {
		case !exists:
			problems = append(problems, key+" 未读，不在本轮候选中")
		case !s.read[id]:
			problems = append(problems, key+" 尚未读取原文")
		case doc.DocumentType == corpus.DocumentStatute:
			hasStatute = true
		default:
			problems = append(problems, key+" 法律结论只引法条，类案请另用 guidance。")
		}
	}
	if !hasStatute && len(problems) == 0 {
		problems = append(problems, path+" 缺少已读法条")
	}
	return problems
}

func (s *runState) correction(problems []string) agent.Rejection {
	ids := []string{}
	for _, id := range s.order {
		if s.read[id] && s.byID[id].DocumentType == corpus.DocumentStatute {
			ids = append(ids, s.byID[id].Topic+"/"+id)
		}
	}
	hint := strings.Join(problems, "。") + "。已读法条 topic/id（只传斜线后的 ID）：" + strings.Join(ids, "、") + "。"
	hint += "可补查或用 get_evidence 读取候选。"
	if s.feedback != nil {
		hint += "缺法条也能帮用户准备材料、沟通或核实事实。用 guidance 单独写可执行的建议，" +
			"引用填 []。删去无依据的法律判断，保留原编号并提交整稿。"
	}
	return agent.Rejection{Code: status.InvalidCitation, Hint: hint}
}

func (s *runState) submit(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	return s.prepareAnswer(args, true)
}

// Record only fixed rule names. Hints may include model-provided issue IDs.
func (s *runState) invalidAnswer(rule, path, message string) agent.Rejection {
	s.answerRule = rule
	return invalidParam(path, message)
}

// A statute attached to advice must pass the stronger legal check. Never
// silently drop a source or use this conversion for webpages or cases.
func (s *runState) statuteAdvice(item Issue) bool {
	if s.feedback == nil || item.Status != status.Guidance {
		return false
	}
	if len(item.CitationIDs) == 0 || len(item.WebIDs) > 0 {
		return false
	}
	for _, id := range item.CitationIDs {
		if !s.read[id] || s.byID[id].DocumentType != corpus.DocumentStatute {
			return false
		}
	}
	return true
}

func (s *runState) prepareAnswer(args json.RawMessage, final bool) (json.RawMessage, error) {
	s.answerRule = ""
	var input struct {
		MemorySuggestion *MemorySuggestion `json:"memory_suggestion"`
		Note             string            `json:"note"`
		Issues           []struct {
			Issue
			Gap            string   `json:"gap"`
			IssueID        string   `json:"issue_id"`
			CalculationIDs []string `json:"calculation_ids"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(args, &input); err != nil || len(input.Issues) == 0 || len(input.Issues) > maxIssues {
		return nil, agent.Rejection{Code: status.InvalidArguments}
	}
	if s.feedback == nil {
		s.partial = []Issue{}
	}

	problems := []string{}
	answer := submittedAnswer{
		MemorySuggestion: input.MemorySuggestion,
		Note:             shortReport(input.Note),
		Issues:           make([]Issue, 0, len(input.Issues)),
	}
	ids := make([]string, len(input.Issues))
	seen := map[string]bool{}
	for i, part := range input.Issues {
		id := part.IssueID
		if id == "" {
			id = "p" + strconv.Itoa(i+1)
		}
		if seen[id] {
			return nil, s.invalidAnswer("duplicate_issue_id", "issues[].issue_id", "issue_id 必须各不相同。")
		}
		ids[i] = id
		seen[id] = true
	}
	if s.feedback != nil {
		omitted := []string{}
		for _, id := range s.feedback.required {
			if !seen[id] {
				omitted = append(omitted, id)
			}
		}
		if len(omitted) > 0 {
			return nil, s.invalidAnswer("missing_issue_id", "issues[].issue_id", "issue_id 缺少事项 "+strings.Join(omitted, "、")+"。请保留原编号，提交含通过项和明确缺口的完整答复。")
		}
	}
	for index, submitted := range input.Issues {
		item := submitted.Issue
		if item.CitationIDs == nil {
			item.CitationIDs = []string{}
		}
		if s.statuteAdvice(item) {
			item.Status = status.Answered
		}
		if len(item.WebIDs) > 0 && item.Status != status.Guidance {
			return nil, s.invalidAnswer("web_status", "web_ids", "官网资料请单独用 guidance 引用，法律主张只引法条。")
		}
		if item.Status == status.Guidance {
			for _, id := range item.WebIDs {
				if _, ok := s.opened[id]; !ok {
					return nil, s.invalidAnswer("unread_web_id", "web_ids", "请先 open_page，使用返回的正文片段 id。")
				}
			}
			for _, id := range item.CitationIDs {
				if !s.read[id] || s.byID[id].DocumentType != corpus.DocumentCase {
					return nil, s.invalidAnswer("invalid_case_id", "citation_ids", "guidance 的 citation_ids 只填本轮已读案例编号，网页片段填 web_ids。")
				}
			}
		} else if item.Status != status.Answered {
			item.CitationIDs = []string{}
		}
		if len(item.CitationIDs) > maxCitations {
			return nil, agent.Rejection{Code: status.InvalidArguments}
		}
		item.Text = redact(strings.TrimSpace(item.Text))
		switch item.Status {
		case status.Answered:
			if faults := s.citationProblems(index, item); len(faults) > 0 {
				s.audit.record(index, "citation_invalid", len(item.CitationIDs))
				problems = append(problems, faults...)
				answer.Issues = append(answer.Issues, Issue{
					withheld: "invalid_citation", notice: true, Topic: item.Topic,
					Status: status.InsufficientEvidence, CitationIDs: []string{},
					Text: "这一部分的引用未通过核对，暂时无法确认。",
				})
				continue
			}
			if !validText(item.Text, maxIssueRunes) {
				return nil, s.invalidAnswer("invalid_issue_text", "issues[].text", "text 请提供非空段落正文。")
			}
		case status.NeedsClarification, status.OutOfScope, status.Guidance:
			if item.Status == status.Guidance && s.feedback == nil {
				return nil, s.invalidAnswer("guidance_status", "issues[].status", "guidance 需要复核工具。")
			}
			if !validText(item.Text, maxIssueRunes) {
				return nil, s.invalidAnswer("invalid_issue_text", "issues[].text", "text 请提供非空段落正文。")
			}
		case status.NeedsReview, status.InsufficientEvidence:
			if item.Text == "" || s.feedback == nil {
				item.notice = true
				item.Text = missing(submitted.Gap)
				if item.Status == status.NeedsReview {
					item.Text = uncheckedNotice
				}
				if s.feedback != nil && (item.Text == mixedNotice || item.Text == uncheckedNotice) {
					item.withheld = "empty_gap"
				}
			} else if !validText(item.Text, maxIssueRunes) {
				return nil, s.invalidAnswer("invalid_issue_text", "issues[].text", "text 请提供非空段落正文。")
			}
		default:
			return nil, agent.Rejection{Code: status.InvalidArguments}
		}
		for _, id := range submitted.CalculationIDs {
			computed, exists := s.calculations[id]
			if !exists || computed.IssueID != submitted.IssueID || item.Status != status.Answered {
				return nil, s.invalidAnswer("invalid_calculation_id", "issues[].calculation_ids", "calculation_ids 仅用本事项已返回的计算编号。")
			}
			item.Text += "\n\n" + computed.display()
		}
		answer.Issues = append(answer.Issues, item)
	}
	if s.feedback != nil {
		s.feedback.required = ids
	}
	if len(problems) > 0 && (s.feedback == nil || !slices.ContainsFunc(answer.Issues, reviewable)) {
		if s.feedback == nil && final && slices.ContainsFunc(answer.Issues, reviewable) {
			s.partial = answer.Issues
		}
		return nil, s.correction(problems)
	}
	if s.feedback != nil {
		s.feedback.pending = answer.Issues
		s.feedback.citationProblems = problems
	}
	if final {
		s.partial = nil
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
