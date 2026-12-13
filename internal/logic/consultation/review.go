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
	mixedNotice       = "可以先按时间整理已有记录，区分双方约定、已经发生的事和你希望解决的问题。"
	uncheckedNotice   = "这部分未完成原文核对，暂不提供结论。"
	unsupportedNotice = "这部分缺少直接支持结论的法条。"
	maxConditionRunes = 80
	minAnchorRunes    = 2
)

type reviewClaim struct {
	Index int      `json:"index"`
	Text  string   `json:"text"`
	IDs   []string `json:"citation_ids"`
}

type reviewInput struct {
	TaskHint string `json:"task_hint,omitempty"`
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
        "verdict":{"enum":["rule","applied","missing_fact","missing_condition","wrong_scope","unsupported","unrelated","mixed"]},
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

func (s *runState) reviewData(m matterState, issues []Issue) reviewInput {
	in := reviewInput{audit: s.audit, Question: s.question, Matter: m, Statutes: make(map[string]candidate)}
	for i, item := range issues {
		if item.Status != status.Answered {
			continue
		}
		claim := reviewClaim{Index: i, Text: item.Text, IDs: []string{}}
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

// Before a correction the reports are still useful background, but cannot
// establish a prerequisite for a definite application on their own.
func (in reviewInput) reported(fact string) bool {
	if len([]rune(strings.TrimSpace(fact))) < minAnchorRunes {
		return false
	}
	if strings.Contains(in.Question, fact) {
		return true
	}
	if correction.MatchString(in.Question) {
		return false
	}
	for i := len(in.Matter.Events) - 1; i >= 0; i-- {
		event := in.Matter.Events[i]
		if strings.Contains(event.Text, fact) {
			return true
		}
		if event.Correction {
			break
		}
	}
	return false
}

func (in reviewInput) supported(claim reviewClaim, j judgment) bool {
	return in.reason(claim, j) == "accepted"
}

func (in reviewInput) reason(claim reviewClaim, j judgment) string {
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
		switch j.Verdict {
		case "missing_fact", "missing_condition":
			item.Text = "你可以补充事情发生的时间、双方的约定和目前的进展，方便进一步判断。"
			for _, q := range j.Quotes {
				if !in.anchored(claim, q) || len([]rune(q.Quote)) > maxConditionRunes {
					continue
				}
				if j.Verdict == "missing_fact" {
					item.Status = status.NeedsClarification
					item.Text = "条文提到“" + q.Quote + "”。你的情况符合这一点吗？"
				} else {
					item.Text = "还需核对条文中的条件或例外：“" + q.Quote + "”。暂时不能确认这条规定适用。"
				}
				break
			}
		case "wrong_scope":
			item.Text = "你和对方是什么关系？这会影响适用的规定。"
		case "mixed":
			item.Text = mixedNotice
			retry = append(retry, claim)
		case "unsupported", "unrelated":
			item.Text = unsupportedNotice
		default:
			item.Status = status.NeedsReview
			item.Text = uncheckedNotice
			retry = append(retry, claim)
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
		if len(sent) > 0 && (quotes+len(claim.IDs))*reviewTokensPerCitation > limits.MaxOutput {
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
		quotes += len(claim.IDs)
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
		if count != 1 || ((j.Verdict == "rule" || j.Verdict == "applied") && reason != "accepted") {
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
	const maxReviewPasses = 2
	for pass := 0; pass < maxReviewPasses && len(input.Claims) > 0; pass++ {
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
		input.Claims = append(pending, retry...)
		if len(retry) > 0 && input.audit != nil {
			input.Feedback = input.audit.failures
		}
	}
	for _, pending := range input.Claims {
		input.audit.record(pending.Index, "unverified", len(pending.IDs))
	}
	return checked, total
}
