package consultation

import (
	"context"
	"encoding/json"
	"slices"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func budgetStop(reason status.Code) bool {
	return reason == status.ModelBudget || reason == status.TokenBudget || reason == status.ToolBudget
}

func canRecover(reason status.Code, issues []Issue) bool {
	if !budgetStop(reason) && reason != status.TerminalRejected && reason != status.Completed && reason != status.InvalidModelOutput {
		return false
	}
	return !slices.ContainsFunc(issues, func(i Issue) bool {
		return i.Status != status.InsufficientEvidence && i.Status != status.NeedsReview
	})
}

// Try one fresh submission using only delivered statutes. Keep the failed
// draft out of both the new prompt and the independent review.
func (s *Service) recoverAnswer(ctx context.Context, state *runState, m matterState, used agent.Result, runID string, reviewed []reviewClaim) ([]Issue, int) {
	if len(state.read) == 0 || ctx.Err() != nil {
		return nil, 0
	}
	state.audit.setPhase("repair")
	proposal := submittedAnswer{}

	limits := s.limits
	if limits.ModelCalls-used.ModelCalls < 2 || limits.ToolCalls-used.ToolCalls < 2 {
		return nil, 0
	}
	limits.ModelCalls, limits.ToolCalls = 1, 1
	limits.Tokens -= used.Tokens + reviewReserve
	if limits.Tokens <= 0 {
		return nil, 0
	}
	data := state.reviewData(m, nil)
	if state.target != nil {
		data.TaskHint = singleRepairHint
	}
	for _, id := range state.order {
		d := state.byID[id]
		if state.target != nil && !slices.Contains(state.target.IDs, id) {
			continue
		}
		if state.read[id] && d.DocumentType == corpus.DocumentStatute {
			data.Statutes[id] = modelEvidence(d)
		}
	}
	if len(data.Statutes) == 0 {
		return nil, 0
	}
	if state.audit != nil {
		data.Feedback = state.audit.failures
	}
	raw, _ := json.Marshal(data)
	turn := agent.Turn{System: []agent.Message{{Role: agent.RoleSystem, Content: repairPrompt}}, Question: agent.Message{Role: agent.RoleUser, Content: string(raw)}}
	tools := slices.DeleteFunc(state.tools(), func(t agent.Tool) bool { return t.Definition.Name != submitAnswer })
	if state.target != nil {
		tools[0].Definition.Description = singleRepairDescription
	}
	runner, err := agent.New(s.model, tools, limits)
	if err != nil {
		return nil, 0
	}
	retry := runner.RunTurn(ctx, turn, s.observe(runID, "repair"), nil)
	spent := retry.Tokens
	used.Tokens += spent
	used.ModelCalls += retry.ModelCalls
	used.ToolCalls += retry.ToolCalls
	if retry.StopReason != status.Completed || json.Unmarshal(retry.Answer, &proposal) != nil {
		return nil, spent
	}
	proposal.Issues = slices.DeleteFunc(proposal.Issues, func(i Issue) bool {
		// A rejected claim cannot get another vote unchanged.
		if state.target != nil && !state.target.permits(i) {
			return true
		}
		return i.Status != status.Answered || state.citationProblem(i) != "" ||
			slices.ContainsFunc(reviewed, func(c reviewClaim) bool { return c.Text == i.Text })
	})
	if len(proposal.Issues) == 0 {
		return nil, spent
	}
	data = state.reviewData(m, proposal.Issues)
	state.audit.setPhase("repair_review")
	checked, audit := s.review(ctx, data, used, s.observe(runID, "repair_review"))
	spent += audit.Tokens
	if audit.StopReason != status.Completed {
		return nil, spent
	}
	data.apply(proposal.Issues, checked)
	return slices.DeleteFunc(proposal.Issues, func(i Issue) bool { return i.Status != status.Answered }), spent
}

// Repair one missing conclusion without re-voting on accepted claims or
// exposing unrelated evidence. Keep the original result if repair fails.
func (t reviewClaim) permits(i Issue) bool {
	return i.Text != t.Text && !slices.ContainsFunc(i.CitationIDs, func(id string) bool { return !slices.Contains(t.IDs, id) })
}

func (s *runState) partialTarget(issues []Issue, retry []reviewClaim) *reviewClaim {
	used := map[string]bool{}
	for _, issue := range issues {
		for _, id := range issue.CitationIDs {
			used[id] = true
		}
	}
	for _, c := range retry {
		if !slices.ContainsFunc(c.IDs, func(id string) bool { return used[id] }) {
			return &c
		}
	}
	return nil
}
