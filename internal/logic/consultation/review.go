package consultation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

const (
	mixedNotice       = "部分内容缺少可核实的依据，暂时无法确认。"
	uncheckedNotice   = "这部分未完成原文核对，暂不提供结论。"
	unsupportedNotice = "这部分缺少直接支持结论的法条。"

	minAnchorRunes = 2
)

type reviewClaim struct {
	PartCount int      `json:"part_count,omitempty"`
	Parts     []string `json:"parts,omitempty"`
	Retry     string   `json:"validation_failure,omitempty"`
	Reference bool     `json:"reference,omitempty"`
	Question  bool     `json:"uncited,omitempty"`
	Index     int      `json:"index"`
	Text      string   `json:"text"`
	IDs       []string `json:"citation_ids"`
}

type reviewInput struct {
	draft          string
	Ordered        []string         `json:"ordered_draft,omitempty"`
	Recent         []reviewExchange `json:"recent_dialogue,omitempty"`
	Reviewed       map[int]string   `json:"reviewed_paragraphs,omitempty"`
	ParagraphCount int              `json:"paragraph_count,omitempty"`
	Indices        []int            `json:"expected_indices"`
	Correction     *correction      `json:"parameter_error,omitempty"`
	audit          *validationAudit
	Feedback       []string             `json:"validation_failures,omitempty"`
	Question       string               `json:"question"`
	Matter         matterState          `json:"matter"`
	Claims         []reviewClaim        `json:"claims"`
	Statutes       map[string]candidate `json:"statutes"`
}

type passageQuote struct {
	ID    string `json:"id"`
	Quote string `json:"quote"`
}

type judgment struct {
	UnsupportedParts []int          `json:"unsupported_parts,omitempty"`
	Proof            []string       `json:"proof,omitempty"`
	Reason           string         `json:"reason,omitempty"`
	Index            int            `json:"index"`
	Verdict          string         `json:"verdict"`
	Quotes           []passageQuote `json:"quotes"`
	Facts            []string       `json:"facts"`
	FactSources      []string       `json:"fact_sources,omitempty"`
}

type judgments struct {
	Checks []judgment `json:"checks"`
	wholeReview
}

func reviewTool(claims ...reviewClaim) agent.Tool {
	references := slices.ContainsFunc(claims, func(c reviewClaim) bool { return c.Reference })
	return agent.Tool{
		Definition: definition("review_issues", reviewDescription, reviewSchema(references, slices.ContainsFunc(claims, func(c reviewClaim) bool { return len(c.Parts) > 0 }))),
		Terminal:   true,
		Run:        func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) { return raw, nil },
	}
}

// All model-authored text, including non-legal replies and gaps, is reviewed.
func reviewable(i Issue) bool { return !i.notice }

func (s *runState) reviewData(m matterState, issues []Issue) reviewInput {
	in := reviewInput{
		draft: draftID(issues), audit: s.audit, Question: s.question, Matter: m,
		ParagraphCount: len(issues), Statutes: make(map[string]candidate),
	}
	for i, item := range issues {
		if !reviewable(item) {
			if item.withheld == "" {
				in.includeReviewed(reviewClaim{Index: i, Text: item.Text})
			}
			continue
		}
		claim := reviewClaim{Question: item.Status != status.Answered, Index: i, Text: item.Text, IDs: []string{}}
		for _, id := range item.WebIDs {
			if ref, ok := s.opened[id]; ok {
				in.Statutes[id] = candidate{ID: id, Title: ref.Title, DocumentType: "web", Excerpt: ref.Excerpt}
				claim.IDs = append(claim.IDs, id)
			}
		}
		for _, id := range item.CitationIDs {
			doc := s.byID[id]
			if s.read[id] && (doc.DocumentType == corpus.DocumentStatute || doc.DocumentType == corpus.DocumentCase) {
				in.Statutes[id] = modelEvidence(doc)
				claim.IDs = append(claim.IDs, id)
			}
		}
		if item.Status == status.Guidance && len(claim.IDs) > 0 {
			claim.Question = false
			claim.Reference = true
		}
		if !claim.Question && !claim.Reference && len(claim.IDs) > 0 {
			claim.Parts = claimParts(claim.Text)
			claim.PartCount = len(claim.Parts)
		}
		in.Claims = append(in.Claims, claim)
	}
	return in
}

// Previously verified paragraphs supply context for the whole answer. They
// never enter expected_indices, the source list or the user's factual record.
func (in *reviewInput) includeReviewed(claim reviewClaim) {
	if in.Reviewed == nil {
		in.Reviewed = make(map[int]string)
	}
	in.Reviewed[claim.Index] = claim.Text
}

func (in reviewInput) anchored(claim reviewClaim, q passageQuote) bool {
	quote := strings.TrimSpace(q.Quote)
	return slices.Contains(claim.IDs, q.ID) && len([]rune(quote)) >= minAnchorRunes &&
		strings.Contains(in.Statutes[q.ID].Excerpt, quote)
}

// Check provenance only. The reviewer evaluates supersession and modality.
func (in reviewInput) reported(fact string) bool {
	return in.factMatches(fact, "") > 0
}

func (in reviewInput) factMatches(fact, source string) int {
	if len([]rune(strings.TrimSpace(fact))) < minAnchorRunes {
		return 0
	}
	count := 0
	if (source == "" || source == "current") && strings.Contains(in.Question, fact) {
		count++
	}
	for _, event := range in.Matter.Events {
		if (source == "" || source == event.Source) && event.contains(fact) {
			count++
		}
	}
	return count
}

func (in reviewInput) supported(claim reviewClaim, j judgment) bool {
	return in.reason(claim, j) == "accepted"
}

func (in reviewInput) reason(claim reviewClaim, j judgment) string {
	if len(j.UnsupportedParts) > 0 && j.Verdict != "mixed" {
		return "part_mismatch"
	}
	if len(j.FactSources) > 0 && len(j.FactSources) != len(j.Facts) {
		return "fact_mismatch"
	}
	if j.Verdict == "question" {
		if claim.Question && len(claim.IDs) == 0 && len(j.Quotes) == 0 && len(j.Facts) == 0 {
			return "accepted"
		}
		return "invalid_verdict"
	}
	switch j.Verdict {
	case "mixed", "wrong_scope", "missing_fact", "missing_condition", "unsupported", "unrelated":
		return j.Verdict
	case "reference":
		if !claim.Reference || len(j.Facts) > 0 {
			return "invalid_verdict"
		}
	case "rule", "applied":
		if claim.Reference {
			return "invalid_verdict"
		}
	default:
		return "invalid_verdict"
	}
	if len(claim.IDs) == 0 {
		return "no_statute"
	}
	if len(j.Quotes) == 0 {
		return "no_quotes"
	}
	excerpts := map[passageQuote]bool{}
	seen := map[string]bool{}
	for _, q := range j.Quotes {
		q.Quote = strings.TrimSpace(q.Quote)
		if excerpts[q] {
			return "duplicate_quote"
		}
		if !slices.Contains(claim.IDs, q.ID) {
			return "wrong_source"
		}
		if !in.anchored(claim, q) {
			return "quote_mismatch"
		}
		seen[q.ID] = true
		excerpts[q] = true
	}
	for _, id := range claim.IDs {
		if !seen[id] {
			return "missing_source"
		}
	}
	if len(claim.Parts) > 0 && !partsAnchored(claim, j.Proof, seen) {
		return "part_mismatch"
	}
	if j.Verdict == "applied" && len(j.Facts) == 0 {
		return "missing_facts"
	}
	for i, fact := range j.Facts {
		var source string
		if len(j.FactSources) > 0 {
			source = j.FactSources[i]
		}
		switch in.factMatches(fact, source) {
		case 0:
			return "fact_mismatch"
		case 1:
			continue
		default:
			return "ambiguous_fact"
		}
	}
	return "accepted"
}

func (in reviewInput) apply(issues []Issue, result judgments) []reviewClaim {
	rejected := []reviewClaim{}
	checks := make(map[int]judgment)
	for _, j := range result.Checks {
		if _, duplicate := checks[j.Index]; duplicate {
			j = judgment{Index: j.Index}
		}
		checks[j.Index] = j
	}
	for _, claim := range in.Claims {
		j := checks[claim.Index]
		if in.supported(claim, j) {
			continue
		}
		item := &issues[claim.Index]
		item.withheld = "unverified"
		item.CitationIDs = []string{}
		item.WebIDs = nil
		item.Status = status.InsufficientEvidence
		rejected = append(rejected, claim)
		item.Text = unsupportedNotice
		if claim.Question || claim.Reference || j.Verdict == "unrelated" {
			item.Text = "这部分答复未能解决你的问题，请重试。"
		}
		if j.Verdict == "" || j.Verdict == "rule" || j.Verdict == "applied" {
			item.Status = status.NeedsReview
			item.Text = uncheckedNotice
		}
	}
	return rejected
}

// Allow room for the verdict, echoed IDs, verbatim quotes and factual anchors.
// This is a packing target, not a reason to truncate an individual claim.
const reviewTokensPerCitation = 256

// Pack complete claims with their own statutes. A single oversized claim
// must not block the remaining independent claims.
func (in reviewInput) fit(limits agent.Limits, tool agent.Definition) (agent.Turn, []reviewClaim) {
	turn, sent := in.fitPrompt(limits, tool, reviewPrompt)
	if len(sent) > 0 {
		return turn, sent
	}
	// Drop only redundant examples before giving up on a complete source.
	return in.fitPrompt(limits, tool, compactReviewPrompt)
}

func (in reviewInput) fitPrompt(limits agent.Limits, tool agent.Definition, prompt string) (agent.Turn, []reviewClaim) {
	if slices.ContainsFunc(in.Claims, func(c reviewClaim) bool { return len(c.Parts) > 0 }) {
		prompt += "\n对有 parts 的法条段逐小句检查，不得以常识补足附加结论。判 rule 或 applied 时除 quotes 外还要给 proof 字符串数组，长度严格等于 part_count，与 parts 同序，每项为直接支持该小句的本段法条 ID 字符串，可以重复。示例：两句都由 a 支持时 proof 为 [\"a\",\"a\"]。条文仅涉及程序时不能支持成本、期限或效果。任一判断找不到依据，判 mixed，unsupported_parts 列出缺依据的 parts 序号（第一句为 1），reason 点明缺口，不填 proof。"
	}
	for _, c := range in.Claims {
		if c.Reference {
			prompt += "\n" + referenceReviewPrompt
			break
		}
	}
	turn := agent.Turn{System: []agent.Message{{Role: agent.RoleSystem, Content: prompt}}}
	tryBatch := func(batch reviewInput) bool {
		if len(batch.Reviewed) > 0 && batch.coversDraft() {
			batch.Ordered = make([]string, batch.ParagraphCount)
			for i := range batch.Ordered {
				batch.Ordered[i] = batch.Reviewed[i]
			}
			for _, claim := range batch.Claims {
				batch.Ordered[claim.Index] = claim.Text
			}
		}
		raw, _ := json.Marshal(batch)
		msg := agent.Message{Role: agent.RoleUser, Content: string(raw)}
		cost := agent.EstimateRequest(agent.Request{
			Messages: []agent.Message{turn.System[0], msg}, Tools: []agent.Definition{tool}, MaxOutput: limits.MaxOutput,
		})
		if cost > limits.Tokens {
			return false
		}
		turn.Question = msg
		return true
	}
	var selected reviewInput
	quotes := 0
	for _, claim := range in.Claims {
		if len(selected.Claims) > 0 && (quotes+max(1, len(claim.IDs)))*reviewTokensPerCitation > limits.MaxOutput {
			continue
		}
		batch := in
		batch.Recent, batch.Reviewed = nil, nil
		batch.Claims = append(selected.Claims, claim)
		batch.Indices = make([]int, 0, len(batch.Claims))
		batch.Statutes = make(map[string]candidate)
		for _, c := range batch.Claims {
			batch.Indices = append(batch.Indices, c.Index)
			for _, id := range c.IDs {
				batch.Statutes[id] = in.Statutes[id]
			}
		}
		if !tryBatch(batch) {
			continue
		}
		selected = batch
		quotes += max(1, len(claim.IDs))
	}
	if len(selected.Claims) == 0 {
		return turn, nil
	}
	// Preserve complete sources first, then the rest of this draft and the
	// most recent exchanges that fit. Optional context must not force a split.
	if len(in.Reviewed) > 0 {
		selected.Reviewed = in.Reviewed
		if !tryBatch(selected) {
			selected.Reviewed = nil
		}
	}
	// Expand only user reports that fit, newest first. Never let optional
	// history displace an excerpt or a previously verified paragraph.
	selected.Matter.Events = slices.Clone(in.Matter.Events)
	for i := len(selected.Matter.Events) - 1; i >= 0; i-- {
		event := &selected.Matter.Events[i]
		if event.original == "" || event.Text == event.original {
			continue
		}
		event.Text = event.original
		if !tryBatch(selected) {
			event.Text = in.Matter.Events[i].Text
		}
	}
	for i := len(in.Recent) - 1; i >= 0; i-- {
		selected.Recent = in.Recent[i:]
		if !tryBatch(selected) {
			break
		}
	}
	return turn, selected.Claims
}

// Only an omitted or malformed check can be repaired. A substantive rejection
// is final. Never accept a verdict for an index absent from this exact batch.
func (in *reviewInput) collect(shown reviewInput, batch judgments, checked *judgments) []reviewClaim {
	var retry []reviewClaim
	for _, claim := range shown.Claims {
		var j judgment
		count := 0
		for _, check := range batch.Checks {
			if check.Index == claim.Index {
				j = check
				count++
			}
		}
		reason := in.reason(claim, j)
		// The quote must exist in both the original ledger and the view
		// delivered to this reviewer. A guessed middle fragment is not enough.
		if reason == "accepted" && len(j.Facts) > 0 && !shown.supported(claim, j) {
			reason = "fact_mismatch"
		}
		if count == 0 {
			reason = "missing_index"
		} else if count > 1 {
			reason = "duplicate_index"
		}
		in.audit.record(claim.Index, reason, len(claim.IDs), len(j.Quotes))
		positive := slices.Contains([]string{"rule", "applied", "reference", "question"}, j.Verdict)
		if count != 1 || (positive && reason != "accepted") {
			claim.Retry = reason
			switch reason {
			case "ambiguous_fact", "fact_mismatch":
				claim.Retry += "，从用户原话连续摘录，fact_sources 按 facts 顺序列出 message_id 或 current。无法定位时判 missing_fact。"
			case "part_mismatch":
				claim.Retry += fmt.Sprintf("，proof 需要 %d 个来源 ID，收到 %d 个。按 parts 顺序每句一个，可重复，仅限本段 quotes 中的 ID。任一句没有直接依据判 mixed，指出应删除的原句。", len(claim.Parts), len(j.Proof))
			case "missing_facts":
				claim.Retry += "，applied 须摘录用户原话，只有一般规则才用 rule，缺必要事实请退回。"
			case "invalid_verdict":
				switch {
				case claim.Question:
					claim.Retry += "，无引用段仅可用 question 通过，夹带法律效果请退回。"
				case claim.Reference:
					claim.Retry += "，案例和网页仅可用 reference 通过，须摘录每个来源。"
				default:
					claim.Retry += "，本段是法条。一般规则用 rule，个案适用用 applied，无法证实请退回。"
				}
			}
			retry = append(retry, claim)
			continue
		}
		checked.Checks = append(checked.Checks, j)
		if reason == "accepted" {
			in.includeReviewed(claim)
		}
	}
	return retry
}

func (s *Service) review(
	ctx context.Context,
	input reviewInput,
	draft agent.Result,
	observe func(agent.Event),
) (judgments, agent.Result) {
	var checked judgments
	var total agent.Result
	// Limit retries per claim. A later batch deserves the same chance
	// to correct an invalid anchor as the first one.
	attempted := map[int]bool{}
	corrections := 0
	batchLimit := len(input.Claims)
	for pass := 0; len(input.Claims) > 0; pass++ {
		limits := s.limits
		if draft.ModelCalls+total.ModelCalls >= limits.ModelCalls {
			if pass == 0 {
				total.StopReason = status.ModelBudget
			}
			break
		}
		if draft.ToolCalls+total.ToolCalls >= limits.ToolCalls {
			if pass == 0 {
				total.StopReason = status.ToolBudget
			}
			break
		}
		limits.ModelCalls, limits.ToolCalls = 1, 1
		limits.Tokens -= draft.Tokens + total.Tokens
		tool := reviewTool(input.Claims...)
		view := input
		view.Claims = input.Claims[:min(batchLimit, len(input.Claims))]
		turn, sent, anchors := view.pack(limits, tool.Definition)
		if len(sent) == 0 {
			if pass == 0 {
				total.StopReason = status.TokenBudget
			}
			break
		}
		probe := &reviewFormat{Model: s.model}
		runner, err := agent.New(probe, []agent.Tool{tool}, limits)
		if err != nil {
			total.StopReason = status.InvalidModelOutput
			break
		}
		malformed := false
		input.Correction = nil
		run := runner.RunTurn(ctx, turn, func(e agent.Event) {
			if observe != nil {
				observe(e)
			}
			if e.Kind == agent.EventTool && e.Code == status.InvalidArguments {
				c := parameterError(e, tool.Definition.Parameters)
				input.Correction = &c
				malformed = e.ValidationRule == "json_object"
				if malformed {
					c.Message += probe.hint()
					if a := input.audit; a != nil && a.logger != nil {
						a.logger.Info("consultation review format", "run_id", a.runID, "category", probe.category)
					}
				}
			}
		}, nil)
		if run.StopReason == status.TerminalRejected {
			run.StopReason = status.InvalidModelOutput
		}
		total.ModelCalls += run.ModelCalls
		total.ToolCalls += run.ToolCalls
		total.Tokens += run.Tokens
		var batch judgments
		if run.StopReason == status.Completed && json.Unmarshal(run.Answer, &batch) != nil {
			run.StopReason = status.InvalidModelOutput
		}
		if run.StopReason == status.InvalidModelOutput && input.Correction != nil && corrections >= maxCorrections {
			total.StopReason = status.ToolCorrectionLimit
			return checked, total
		}
		if run.StopReason == status.InvalidModelOutput && (input.Correction != nil || len(sent) > 1) && corrections < maxCorrections {
			// No usable verdict was returned. Retry within the correction cap and remaining budget.
			corrections++
			// Shorten malformed JSON retries only if both halves can still run.
			// Keep the full queue and paragraph count for coverage checks.
			if malformed && len(sent) > 1 && draft.ModelCalls+total.ModelCalls+2 <= s.limits.ModelCalls &&
				draft.ToolCalls+total.ToolCalls+2 <= s.limits.ToolCalls {
				batchLimit = (len(sent) + 1) / 2
			}
			input.Feedback = append(slices.Clone(input.Feedback), "invalid_review_format")
			total.StopReason = run.StopReason
			continue
		}
		if run.StopReason != status.Completed {
			if len(checked.Checks) == 0 {
				total.StopReason = run.StopReason
			}
			break
		}
		total.StopReason = status.Completed
		corrections = 0
		batchLimit = len(input.Claims)
		// Only trust an assessment of the exact paragraphs actually packed.
		// Reviewed paragraphs are optional when space runs out.
		var shown reviewInput
		if json.Unmarshal([]byte(turn.Question.Content), &shown) != nil {
			total.StopReason = status.InternalError
			break
		}
		resolved, invalid := anchors.resolve(batch)
		if a := input.audit; len(anchors) > 0 && a != nil && a.logger != nil {
			a.logger.Info("consultation anchors", "run_id", a.runID, "resolved", resolved, "invalid", invalid)
		}
		retry := input.collect(shown, batch, &checked)
		// Retrying a malformed anchor must not give an unchanged draft a
		// second vote after an explicit whole-answer rejection.
		if checked.Whole != wholeFailed && shown.coversDraft() {
			checked.wholeReview = batch.wholeReview
		}
		// Give unsent claims priority over malformed checks. Never reuse a
		// verdict from a batch that did not contain the corresponding claim.
		pending := unsentClaims(input.Claims, sent)
		for _, c := range retry {
			if attempted[c.Index] {
				input.audit.record(c.Index, "unverified", len(c.IDs))
				continue
			}
			attempted[c.Index] = true
			pending = append(pending, c)
		}
		input.Claims = pending
	}
	for _, pending := range input.Claims {
		input.audit.record(pending.Index, "unverified", len(pending.IDs))
	}
	return checked, total
}

// Keep the complete paragraph for scope and qualifications. Parts are
// additional evidence obligations, never independently published fragments.
func claimParts(text string) []string {
	parts := strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("。；;，,！？!?（）()\n", r) })
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	parts = slices.DeleteFunc(parts, func(s string) bool { return s == "" })
	if len(parts) < 2 {
		return nil
	}
	return parts
}

func partsAnchored(c reviewClaim, proof []string, anchored map[string]bool) bool {
	if len(proof) != len(c.Parts) {
		return false
	}
	for _, id := range proof {
		if !anchored[id] {
			return false
		}
	}
	return true
}
