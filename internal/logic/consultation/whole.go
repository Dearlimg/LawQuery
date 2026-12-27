package consultation

import (
	"context"
	"encoding/json"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

const (
	wholePassed    = "passed"
	wholeFailed    = "failed"
	wholeUnchecked = "not_checked"
	wholeMaxOutput = 256
)

type wholeReview struct {
	Whole       string `json:"whole,omitempty"`
	WholeReason string `json:"whole_reason,omitempty"`
}

func wholeFields() schema {
	return schema{
		"whole":        choice("整稿", wholePassed, wholeFailed, wholeUnchecked),
		"whole_reason": schema{"type": "string", "description": "整稿退回的改法", "maxLength": maxEventRunes},
	}
}

// A positive verdict from a partial batch cannot authorize publication.
func (shown reviewInput) coversDraft() bool {
	if shown.ParagraphCount <= 0 || shown.ParagraphCount > maxIssues {
		return false
	}
	seen := make([]bool, shown.ParagraphCount)
	for _, claim := range shown.Claims {
		if claim.Index < 0 || claim.Index >= len(seen) {
			return false
		}
		seen[claim.Index] = true
	}
	for i, yes := range seen {
		if !yes && shown.Reviewed[i] == "" {
			return false
		}
	}
	return true
}

// Run at most one text-only check after all individual claims have passed.
// It cannot change any evidence judgment or start another review loop.
func (f *answerFeedback) checkWhole(ctx context.Context, issues []Issue, used agent.Result, check *agent.ToolCheck) wholeReview {
	unchecked := wholeReview{Whole: wholeUnchecked}
	limits := f.service.limits
	switch {
	case used.ModelCalls+check.Usage.ModelCalls >= limits.ModelCalls:
		check.Stop = status.ModelBudget
		return unchecked
	case used.ToolCalls+check.Usage.ToolCalls >= limits.ToolCalls:
		check.Stop = status.ToolBudget
		return unchecked
	}
	limits.ModelCalls, limits.ToolCalls = 1, 1
	limits.Tokens -= used.Tokens + check.Usage.Tokens
	limits.MaxOutput = min(limits.MaxOutput, wholeMaxOutput)
	if limits.Tokens <= 0 {
		check.Stop = status.TokenBudget
		return unchecked
	}
	tool := agent.Tool{
		Definition: definition("review_draft", "仅判断整稿完整性与一致性", object(wholeFields(), "whole")),
		Terminal:   true,
		Run:        func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) { return raw, nil },
	}
	runner, err := agent.New(f.service.model, []agent.Tool{tool}, limits)
	if err != nil {
		check.Stop = status.InternalError
		return unchecked
	}
	input := struct {
		Question   string           `json:"question"`
		Paragraphs []string         `json:"paragraphs"`
		Recent     []reviewExchange `json:"recent_dialogue,omitempty"`
	}{Question: f.state.question}
	for _, issue := range issues {
		input.Paragraphs = append(input.Paragraphs, issue.Text)
	}
	if len(f.history) > 0 {
		input.Recent = f.history[len(f.history)-1:]
	}
	raw, _ := json.Marshal(input)
	turn := agent.Turn{
		System:   []agent.Message{{Role: agent.RoleSystem, Content: wholePrompt}},
		Question: agent.Message{Role: agent.RoleUser, Content: string(raw)},
	}
	run := runner.RunTurn(ctx, turn, f.service.observe(f.state.audit.runID, "review"), nil)
	check.Usage.ModelCalls += run.ModelCalls
	check.Usage.ToolCalls += run.ToolCalls
	check.Usage.Tokens += run.Tokens
	var verdict wholeReview
	if run.StopReason != status.Completed {
		check.Stop = run.StopReason
		return unchecked
	}
	if json.Unmarshal(run.Answer, &verdict) != nil || verdict.Whole == wholeUnchecked {
		return unchecked
	}
	return verdict
}
