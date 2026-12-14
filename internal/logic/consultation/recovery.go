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
	if !budgetStop(reason) && reason != status.TerminalRejected && reason != status.InvalidModelOutput {
		return false
	}
	return !slices.ContainsFunc(issues, func(i Issue) bool {
		return i.Status != status.InsufficientEvidence && i.Status != status.NeedsReview
	})
}

// Resume with structured feedback and the same evidence ledger. Reserve
// a separate model call for review; rejected drafts never reach that reviewer.
func (s *Service) recoverAnswer(ctx context.Context, state *runState, m matterState, used agent.Result, runID string, reviewed []reviewClaim, findings judgments, capacity int) ([]Issue, int) {
	if capacity <= 0 || (len(state.read) == 0 && len(reviewed) == 0) || ctx.Err() != nil {
		return nil, 0
	}
	state.audit.setPhase("repair")
	proposal := submittedAnswer{}

	limits := s.limits
	if limits.ModelCalls-used.ModelCalls < 2 || limits.ToolCalls-used.ToolCalls < 2 {
		return nil, 0
	}
	limits.ModelCalls -= used.ModelCalls + 1
	limits.ToolCalls -= used.ToolCalls + 1
	limits.Tokens -= used.Tokens + reviewReserve
	if limits.Tokens <= 0 {
		return nil, 0
	}
	data := state.reviewData(m, nil)
	for _, claim := range reviewed {
		idx := slices.IndexFunc(findings.Checks, func(j judgment) bool { return j.Index == claim.Index })
		if idx >= 0 {
			j := findings.Checks[idx]
			if j.Verdict == "rule" || j.Verdict == "applied" || j.Verdict == "question" {
				data.Retained = append(data.Retained, claim.Text)
				continue
			}
			data.Findings = append(data.Findings, j)
		}
		data.Claims = append(data.Claims, claim)
	}
	for _, id := range state.order {
		d := state.byID[id]
		if state.read[id] && d.DocumentType == corpus.DocumentStatute {
			data.Statutes[id] = modelEvidence(d)
		}
	}
	if len(data.Statutes) == 0 && len(data.Claims) == 0 {
		return nil, 0
	}
	if state.audit != nil {
		data.Feedback = state.audit.failures
	}
	raw, _ := json.Marshal(data)
	turn := agent.Turn{System: []agent.Message{{Role: agent.RoleSystem, Content: systemPrompt + "\n" + repairPrompt}}, Question: agent.Message{Role: agent.RoleUser, Content: string(raw)}}
	tools := state.toolsWithCapacity(capacity)
	// Present the revision action first, with further evidence gathering optional.
	for i, t := range tools {
		if t.Definition.Name == submitAnswer {
			tools[0], tools[i] = tools[i], tools[0]
			break
		}
	}
	runner, err := agent.New(s.model, tools, limits)
	if err != nil {
		return nil, 0
	}
	state.partial = nil // Never reuse an earlier draft if the repair fails.
	retry := runner.RunTurn(ctx, turn, s.observe(runID, "repair"), nil)
	spent := retry.Tokens
	used.Tokens += spent
	used.ModelCalls += retry.ModelCalls
	used.ToolCalls += retry.ToolCalls
	switch {
	case retry.StopReason == status.Completed:
		if json.Unmarshal(retry.Answer, &proposal) != nil {
			return nil, spent
		}
	case retry.StopReason == status.TerminalRejected || budgetStop(retry.StopReason):
		proposal.Issues = state.partial
	default:
		return nil, spent
	}
	proposal.Issues = slices.DeleteFunc(proposal.Issues, func(i Issue) bool {
		// A rejected claim cannot get another vote unchanged.
		return !reviewable(i) || (i.Status == status.Answered && state.citationProblem(i) != "") ||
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
	return slices.DeleteFunc(proposal.Issues, func(i Issue) bool { return !reviewable(i) }), spent
}

// Commit only independently verified additions. Reserve all original
// accepted answers, clarification questions and explicit evidence gaps.
func mergeRevisions(original []Issue, rejected []reviewClaim, additions []Issue) []Issue {
	failed := map[int]bool{}
	for _, claim := range rejected {
		failed[claim.Index] = true
	}
	kept := make([]Issue, 0, maxIssues)
	insert := -1
	for i, item := range original {
		if failed[i] {
			if insert < 0 {
				insert = len(kept)
			}
			continue
		}
		kept = append(kept, item)
	}
	if insert < 0 {
		insert = 0
	}
	additions = additions[:min(len(additions), maxIssues-len(kept))]
	return slices.Insert(kept, insert, additions...)
}
