package consultation

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func budgetStop(reason status.Code) bool {
	return reason == status.ModelBudget || reason == status.TokenBudget || reason == status.ToolBudget
}

// A verifier belongs to a single turn. It never composes a revision. Only
// submit_answer can publish a complete draft, in the order supplied by the model.
type answerFeedback struct {
	attempts int
	service  *Service
	state    *runState
	matter   matterState
	history  []reviewExchange
	required []string
	pending  []Issue
	approved json.RawMessage
	fallback []Issue
	denied   map[string]judgment
	verified map[string]judgment
}

func (f *answerFeedback) reserve() agent.Reserve {
	if len(f.approved) > 0 {
		return agent.Reserve{}
	}
	return agent.Reserve{ModelCalls: 1, ToolCalls: 1, Tokens: min(reviewReserve, f.service.limits.Tokens/4)}
}

type issueFinding struct {
	Index   int    `json:"index"`
	ID      string `json:"issue_id"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
}

type verification struct {
	Accepted    bool           `json:"accepted"`
	Findings    []issueFinding `json:"findings"`
	Instruction string         `json:"instruction,omitempty"`
}

// Preview and submission share one initial draft and one correction, including
// schema failures that never reach prepareAnswer. Retrieval and verifier calls
// do not consume an answer attempt.
const maxAnswerAttempts = 2

func (h *turnHooks) limitAnswers(f *answerFeedback, stop context.CancelFunc) {
	h.before = append(h.before, func(req agent.Request) agent.Request {
		if f.attempts > 0 {
			req.Tools = slices.DeleteFunc(slices.Clone(req.Tools), func(t agent.Definition) bool { return t.Name == "review_answer" })
		}
		return req
	})
	h.events = append(h.events, func(e agent.Event) {
		if e.Kind != agent.EventTool || (e.Tool != submitAnswer && e.Tool != "review_answer") {
			return
		}
		f.attempts++
		if f.attempts < maxAnswerAttempts {
			return
		}
		switch e.Code {
		case status.NeedsReview, status.InvalidArguments, status.InvalidCitation, status.TerminalMustBeAlone, status.ToolFailed:
			h.reason = status.TerminalRejected
			stop()
		}
	})
}

func (f *answerFeedback) preview(ctx context.Context, raw json.RawMessage, used agent.Result) agent.ToolCheck {
	return f.check(ctx, raw, used, false)
}

func (f *answerFeedback) submit(ctx context.Context, raw json.RawMessage, used agent.Result) agent.ToolCheck {
	return f.check(ctx, raw, used, true)
}

func (f *answerFeedback) check(ctx context.Context, raw json.RawMessage, used agent.Result, final bool) agent.ToolCheck {
	issues := f.pending
	f.pending = nil
	if len(issues) == 0 || len(issues) != len(f.required) {
		return agent.ToolCheck{Stop: status.InvalidModelOutput}
	}
	if final && bytes.Equal(f.approved, raw) {
		f.state.describe("沿用已通过预审的答复")
		return agent.ToolCheck{}
	}
	f.approved = nil
	data := f.state.reviewData(f.matter, issues)
	checked, usage := f.verify(ctx, data, used)
	result := agent.ToolCheck{Usage: usage}
	if stop := usage.StopReason; stop != status.Completed && stop != status.InvalidModelOutput {
		result.Stop = stop
		return result
	}
	// Keep a safe snapshot for interrupted submissions only. The main agent
	// sees verdicts for the original text in its own tool history.
	safe := slices.Clone(issues)
	rejected := data.apply(safe, checked)
	f.state.reviewSummary(len(data.Claims), len(rejected))
	report := verification{Accepted: len(rejected) == 0, Findings: []issueFinding{}}
	if report.Accepted {
		if final {
			return result
		}
		f.approved = slices.Clone(raw)
	} else {
		if final && usage.StopReason == status.Completed {
			f.fallback = safe
		}
		report.Instruction = "仅剩一次提交。只修订未通过的内容，保留原 issue_id 和已通过段落，提交整稿。最多 " + strconv.Itoa(maxIssues) + " 项，已满时在原项内删减或说明缺口，不要新增事项。"
	}
	for index, id := range f.required {
		report.Findings = append(report.Findings, issueFinding{Index: index, ID: id, Verdict: "accepted"})
	}
	for _, claim := range rejected {
		item := &report.Findings[claim.Index]
		item.Verdict = "unverified"
		if len(claim.IDs) > 1 {
			item.Reason = "本段未完成核验。精简至有直接依据的核心结论，删除其余推断和无关引用。"
		}
	}
	for _, j := range checked.Checks {
		item := &report.Findings[j.Index]
		if item.Verdict == "unverified" {
			item.Verdict = j.Verdict
			item.Reason = shortReport(j.Reason)
		}
	}
	result.Feedback, _ = json.Marshal(report)
	return result
}

// An unchanged, explicitly denied claim must not get a new vote by changing
// its position or its routing label. A different source set permits review.
func (c reviewClaim) key() string {
	ids := slices.Clone(c.IDs)
	slices.Sort(ids)
	key, _ := json.Marshal(append(ids, c.Text))
	return string(key)
}

// The matter, question and source snapshot are immutable during one turn.
// Only reuse a cited judgment for an identical paragraph, index and ordered source IDs.
func (c reviewClaim) exactKey() string {
	key, _ := json.Marshal(c)
	return string(key)
}

func (f *answerFeedback) verify(ctx context.Context, data reviewInput, used agent.Result) (judgments, agent.Result) {
	data.Recent = f.history
	cached := []judgment{}
	pending := make([]reviewClaim, 0, len(data.Claims))
	byIndex := make(map[int]reviewClaim, len(data.Claims))
	for _, claim := range data.Claims {
		if prior, ok := f.denied[claim.key()]; ok {
			prior.Index = claim.Index
			cached = append(cached, prior)
			continue
		}
		if prior, ok := f.verified[claim.exactKey()]; ok && data.supported(claim, prior) {
			cached = append(cached, prior)
			data.includeReviewed(claim)
			continue
		}
		pending = append(pending, claim)
		byIndex[claim.Index] = claim
	}
	if len(pending) == 0 {
		return judgments{Checks: cached}, agent.Result{StopReason: status.Completed}
	}
	if emit := f.state.emit; emit != nil && emit.Enabled() {
		emit.Status("checking", "正在核对答复与依据", StateRunning)
		if step := f.state.currentActivity(); step != nil {
			progress := *step
			progress.Summary = "正在复核 " + strconv.Itoa(len(pending)) + " 段答复与依据"
			f.state.publishActivity(progress)
		}
	}
	f.state.audit.setPhase("review")
	defer f.state.audit.setPhase("draft")
	data.Claims = pending
	checked, usage := f.service.review(ctx, data, used, f.service.observe(f.state.audit.runID, "review"))
	for _, j := range checked.Checks {
		claim := byIndex[j.Index]
		if !data.supported(claim, j) {
			f.denied[claim.key()] = j
		} else if !claim.Question && len(claim.IDs) > 0 {
			if f.verified == nil {
				f.verified = make(map[string]judgment)
			}
			f.verified[claim.exactKey()] = j
		}
	}
	checked.Checks = append(checked.Checks, cached...)
	return checked, usage
}
