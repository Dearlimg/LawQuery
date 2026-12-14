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
	Question bool     `json:"clarification,omitempty"`
	Index    int      `json:"index"`
	Text     string   `json:"text"`
	IDs      []string `json:"citation_ids"`
}

type reviewInput struct {
	Retained []string   `json:"already_verified,omitempty"`
	Findings []judgment `json:"findings,omitempty"`

	audit    *validationAudit
	Feedback []string             `json:"validation_failures,omitempty"`
	Question string               `json:"question"`
	Matter   matterState          `json:"matter"`
	Claims   []reviewClaim        `json:"claims"`
	Statutes map[string]candidate `json:"statutes"`
}

type passageQuote struct {
	ID    string `json:"id"`
	Quote string `json:"quote"`
}

type judgment struct {
	Reason  string         `json:"reason,omitempty"`
	Index   int            `json:"index"`
	Verdict string         `json:"verdict"`
	Quotes  []passageQuote `json:"quotes"`
	Facts   []string       `json:"facts"`
}

type judgments struct {
	Checks []judgment `json:"checks"`
}

func reviewTool() agent.Tool {
	schema := fmt.Sprintf(`{"type":"object","additionalProperties":false,"required":["checks"],"properties":{
        "checks":{"type":"array","minItems":1,"maxItems":%d,"items":{
        "type":"object","additionalProperties":false,"required":["index","verdict","quotes","facts"],"properties":{
        "index":{"type":"integer","minimum":0,"maximum":%d},
        "reason":{"type":"string","maxLength":180},"verdict":{"enum":["question","rule","applied","missing_fact","missing_condition","wrong_scope","unsupported","unrelated","mixed"]},
        "quotes":{"type":"array","maxItems":%d,"items":{"type":"object","additionalProperties":false,
            "required":["id","quote"],"properties":{"id":{"type":"string"},"quote":{"type":"string","minLength":2}}}},
        "facts":{"type":"array","items":{"type":"string","minLength":2}}
        }}}}}`, maxIssues, maxIssues-1, maxCitations)
	return agent.Tool{
		Definition: agent.Definition{Name: "review_issues", Description: reviewDescription, Parameters: json.RawMessage(schema)},
		Terminal:   true,
		Run:        func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) { return raw, nil },
	}
}

func reviewable(i Issue) bool {
	return i.Status == status.Answered || i.Status == status.NeedsClarification
}

func (s *runState) reviewData(m matterState, issues []Issue) reviewInput {
	in := reviewInput{audit: s.audit, Question: s.question, Matter: m, Statutes: make(map[string]candidate)}
	for i, item := range issues {
		if !reviewable(item) {
			continue
		}
		claim := reviewClaim{Question: item.Status == status.NeedsClarification, Index: i, Text: item.Text, IDs: []string{}}
		for _, id := range item.CitationIDs {
			doc := s.byID[id]
			if s.read[id] && doc.DocumentType == corpus.DocumentStatute {
				in.Statutes[id] = modelEvidence(doc)
				claim.IDs = append(claim.IDs, id)
			}
		}
		in.Claims = append(in.Claims, claim)
	}
	return in
}

func (in reviewInput) anchored(claim reviewClaim, q passageQuote) bool {
	quote := strings.TrimSpace(q.Quote)
	return slices.Contains(claim.IDs, q.ID) && len([]rune(quote)) >= minAnchorRunes &&
		strings.Contains(in.Statutes[q.ID].Excerpt, quote)
}

// Check provenance only. The reviewer evaluates supersession and modality.
func (in reviewInput) reported(fact string) bool {
	if len([]rune(strings.TrimSpace(fact))) < minAnchorRunes {
		return false
	}
	if strings.Contains(in.Question, fact) {
		return true
	}
	for i := len(in.Matter.Events) - 1; i >= 0; i-- {
		event := in.Matter.Events[i]
		if strings.Contains(event.Text, fact) {
			return true
		}

	}
	return false
}

func (in reviewInput) supported(claim reviewClaim, j judgment) bool {
	return in.reason(claim, j) == "accepted"
}

func (in reviewInput) reason(claim reviewClaim, j judgment) string {
	if j.Verdict == "question" {
		if claim.Question && len(claim.IDs) == 0 && len(j.Quotes) == 0 && len(j.Facts) == 0 {
			return "accepted"
		}
		return "invalid_verdict"
	}
	switch j.Verdict {
	case "mixed", "wrong_scope", "missing_fact", "missing_condition", "unsupported", "unrelated":
		return j.Verdict
	case "rule", "applied":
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
	if j.Verdict == "applied" && len(j.Facts) == 0 {
		return "missing_facts"
	}
	for _, fact := range j.Facts {
		if !in.reported(fact) {
			return "fact_mismatch"
		}
	}
	return "accepted"
}

func (in reviewInput) apply(issues []Issue, result judgments) []reviewClaim {
	retry := []reviewClaim{}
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
		item.CitationIDs = []string{}
		item.Status = status.InsufficientEvidence
		retry = append(retry, claim)
		item.Text = unsupportedNotice
		if j.Verdict == "" || j.Verdict == "rule" || j.Verdict == "applied" {
			item.Status = status.NeedsReview
			item.Text = uncheckedNotice
		}
	}
	return retry
}

// Allow room for the verdict, echoed IDs, verbatim quotes and factual anchors.
// This is a packing target, not a reason to truncate an individual claim.
const reviewTokensPerCitation = 256

// Pack complete claims with their own statutes. A single oversized claim
// must not block the remaining independent claims.
func (in reviewInput) fit(limits agent.Limits, tool agent.Definition) (agent.Turn, []reviewClaim) {
	turn := agent.Turn{System: []agent.Message{{Role: agent.RoleSystem, Content: reviewPrompt}}}
	var sent []reviewClaim
	quotes := 0
	for _, claim := range in.Claims {
		if len(sent) > 0 && (quotes+max(1, len(claim.IDs)))*reviewTokensPerCitation > limits.MaxOutput {
			continue
		}
		batch := in
		batch.Claims = append(sent, claim)
		batch.Statutes = make(map[string]candidate)
		for _, c := range batch.Claims {
			for _, id := range c.IDs {
				batch.Statutes[id] = in.Statutes[id]
			}
		}
		raw, _ := json.Marshal(batch)
		msg := agent.Message{Role: agent.RoleUser, Content: string(raw)}
		cost := agent.EstimateRequest(agent.Request{
			Messages: []agent.Message{turn.System[0], msg}, Tools: []agent.Definition{tool}, MaxOutput: limits.MaxOutput,
		})
		if cost > limits.Tokens {
			continue
		}
		turn.Question = msg
		sent = batch.Claims
		quotes += max(1, len(claim.IDs))
	}
	return turn, sent
}

// Only an omitted or malformed check can be repaired. A substantive rejection
// is final. Never accept a verdict for an index absent from this exact batch.
func (in reviewInput) collect(sent []reviewClaim, batch judgments, checked *judgments) []reviewClaim {
	var retry []reviewClaim
	for _, claim := range sent {
		var j judgment
		count := 0
		for _, check := range batch.Checks {
			if check.Index == claim.Index {
				j = check
				count++
			}
		}
		reason := in.reason(claim, j)
		if count == 0 {
			reason = "missing_index"
		} else if count > 1 {
			reason = "duplicate_index"
		}
		in.audit.record(claim.Index, reason, len(claim.IDs), len(j.Quotes))
		if count != 1 || ((j.Verdict == "rule" || j.Verdict == "applied" || j.Verdict == "question") && reason != "accepted") {
			retry = append(retry, claim)
			continue
		}
		checked.Checks = append(checked.Checks, j)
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
	tool := reviewTool()
	// Limit retries per claim. A later batch deserves the same chance
	// to correct an invalid anchor as the first one.
	attempted := map[int]bool{}
	retriedBatch := false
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
		turn, sent := input.fit(limits, tool.Definition)
		if len(sent) == 0 {
			if pass == 0 {
				total.StopReason = status.TokenBudget
			}
			break
		}
		runner, err := agent.New(s.model, []agent.Tool{tool}, limits)
		if err != nil {
			total.StopReason = status.InvalidModelOutput
			break
		}
		run := runner.RunTurn(ctx, turn, observe, nil)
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
		if run.StopReason == status.InvalidModelOutput && len(sent) > 1 && !retriedBatch {
			// No usable verdict was returned. Retry the protocol once within the same budget.
			retriedBatch = true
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
		retry := input.collect(sent, batch, &checked)
		// Give unsent claims priority over malformed checks. Never reuse a
		// verdict from a batch that did not contain the corresponding claim.
		pending := slices.DeleteFunc(slices.Clone(input.Claims), func(c reviewClaim) bool {
			return slices.ContainsFunc(sent, func(sc reviewClaim) bool { return sc.Index == c.Index })
		})
		for _, c := range retry {
			if attempted[c.Index] {
				input.audit.record(c.Index, "unverified", len(c.IDs))
				continue
			}
			attempted[c.Index] = true
			pending = append(pending, c)
		}
		input.Claims = pending
		if len(retry) > 0 && input.audit != nil {
			input.Feedback = input.audit.failures
		}
	}
	for _, pending := range input.Claims {
		input.audit.record(pending.Index, "unverified", len(pending.IDs))
	}
	return checked, total
}
