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
	submitted        bool
	attempts         int
	service          *Service
	state            *runState
	matter           matterState
	history          []reviewExchange
	required         []string
	pending          []Issue
	citationProblems []string
	approved         json.RawMessage
	rejectedDraft    []Issue
	fallback         []Issue
	denied           map[string]judgment
	verified         map[string]judgment
	draftPlan        agent.Reserve
	draftReads       int
	reviewed         int
	accepted         int
}

type issueFinding struct {
	Index   int    `json:"index"`
	ID      string `json:"issue_id"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
}

type verification struct {
	wholeReview
	Accepted    bool           `json:"accepted"`
	Findings    []issueFinding `json:"findings"`
	Instruction string         `json:"instruction,omitempty"`
}

// Allow one leading format repair before the first draft. A second malformed
// envelope stops the run. Once reviewed, only one revision is ever allowed.
const maxAnswerAttempts = 2

func (h *turnHooks) limitAnswers(f *answerFeedback, stop context.CancelFunc) {
	h.before = append(h.before, func(req agent.Request) agent.Request {
		if f.submitted {
			req.Tools = slices.DeleteFunc(slices.Clone(req.Tools), func(t agent.Definition) bool { return t.Name == "review_answer" })
		}
		return req
	})
	h.events = append(h.events, func(e agent.Event) {
		if e.Kind != agent.EventTool || (e.Tool != submitAnswer && e.Tool != "review_answer") {
			return
		}
		first := !f.submitted
		f.submitted = true
		if first && e.Code == status.InvalidArguments {
			return
		}
		f.attempts++
		if f.attempts < maxAnswerAttempts && e.Code != status.InvalidArguments {
			return
		}
		switch e.Code {
		case status.NeedsReview, status.InvalidArguments, status.InvalidCitation, status.TerminalMustBeAlone, status.ToolFailed, status.ToolUnavailable:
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
	problems := f.citationProblems
	f.pending = nil
	f.citationProblems = nil
	if len(issues) == 0 || len(issues) != len(f.required) {
		return agent.ToolCheck{Stop: status.InvalidModelOutput}
	}
	if final && len(problems) == 0 && bytes.Equal(f.approved, raw) {
		f.state.describe("沿用已通过预审的答复")
		return agent.ToolCheck{}
	}
	f.approved = nil
	if slices.EqualFunc(issues, f.rejectedDraft, sameParagraph) {
		f.state.describe("整稿未按复核意见修改")
		return agent.ToolCheck{Stop: status.TerminalRejected}
	}
	data := f.state.reviewData(f.matter, issues)
	f.draftPlan = agent.Reserve{}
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
	invalid := 0
	report := verification{Findings: make([]issueFinding, len(issues))}
	for index, id := range f.required {
		item := issueFinding{Index: index, ID: id, Verdict: "accepted"}
		if failure := issues[index].withheld; failure != "" {
			item.Verdict = failure
			if failure == "empty_gap" {
				item.Reason = "请用 guidance 提供本题能立刻做的准备、沟通或核实步骤，或追问会改变选择的关键信息。"
			}
			invalid++
		}
		report.Findings[index] = item
	}
	f.state.reviewSummary(len(data.Claims)+invalid, len(rejected)+invalid)
	f.reviewed = len(data.Claims) + invalid
	f.accepted = len(data.Claims) - len(rejected)
	eligible := len(rejected) == 0 && invalid == 0
	report.wholeReview = checked.wholeReview
	if eligible && len(issues) == 1 && report.Whole == "" {
		// The sole paragraph's relevance verdict covers the entire draft.
		report.Whole = wholePassed
	}
	if eligible && report.Whole != wholePassed && report.Whole != wholeFailed {
		report.wholeReview = f.checkWhole(ctx, issues, used, &result)
	}
	if report.Whole != wholeFailed {
		report.WholeReason = ""
	}
	if report.Whole == wholeFailed {
		f.rejectedDraft = issues
		report.WholeReason = shortReport(report.WholeReason)
	}
	f.state.audit.coverage(len(data.Claims), len(checked.Checks), report.Whole)
	if eligible && report.Whole == wholeUnchecked {
		f.state.describe("已逐段核对，整稿未完成复核")
		if final {
			f.fallback = append(safe, Issue{notice: true, Status: status.NeedsReview, CitationIDs: []string{},
				Text: "各段已分别核对，整稿尚未完成一致性和完整性复核。"})
		}
		if result.Stop == "" {
			result.Stop = status.TerminalRejected
		}
		return result
	}
	report.Accepted = eligible && report.Whole == wholePassed
	if report.Accepted {
		if final {
			return result
		}
		f.approved = slices.Clone(raw)
	} else {
		// Keep one coherent reviewed draft. Never splice advice from one
		// version into a different set of assumptions in another.
		keepPrevious := hasAdviceOrAnswer(f.fallback) && !hasAdviceOrAnswer(safe)
		conflicting := eligible && report.Whole == wholeFailed
		if final && usage.StopReason == status.Completed && !keepPrevious && !conflicting {
			f.fallback = safe
		}
		report.Instruction = "保留原 issue_id 和通过段落，一次提交整稿。最多 " + strconv.Itoa(maxIssues) +
			" 项。逐项修正引用和内容，保留可成立的部分。仍缺依据时，仅保留能独立成立的核心行动。删掉无依据的附带判断，不把它搬进实操段。"
		if len(problems) > 0 {
			report.Instruction += f.state.correction(problems).Hint
		}
		if report.Whole == wholeFailed {
			f.state.describe("整稿需要修订")
			report.Instruction += "整稿未通过，请结合 whole_reason 修正矛盾或漏答，允许调整相关通过段。"
		}
	}
	for _, claim := range rejected {
		item := &report.Findings[claim.Index]
		item.Verdict = "unverified"
		if claim.Question {
			item.Reason = "只保留能独立执行的建议或问题，删去未证实的判断。"
		} else {
			item.Reason = "本段未完成核验。精简至有直接依据的核心结论，删除其余推断和无关引用。"
		}
	}
	for _, j := range checked.Checks {
		item := &report.Findings[j.Index]
		if item.Verdict != "unverified" {
			continue
		}
		item.Verdict = j.Verdict
		if j.Reason != "" {
			item.Reason = shortReport(j.Reason)
		}
		issue := issues[j.Index]
		uncitedAdvice := issue.Status == status.Guidance && len(issue.WebIDs)+len(issue.CitationIDs) == 0
		if j.Verdict == "mixed" && uncitedAdvice {
			item.Reason += " 请改写本项 guidance，只留具体准备动作或沟通话术，删掉附带的法律效果。原样重交无法通过。"
		}
	}
	result.Feedback, _ = json.Marshal(report)
	return result
}

func sameParagraph(a, b Issue) bool {
	return a.Text == b.Text && slices.Equal(a.CitationIDs, b.CitationIDs) && slices.Equal(a.WebIDs, b.WebIDs)
}

func hasAdviceOrAnswer(issues []Issue) bool {
	return slices.ContainsFunc(issues, func(issue Issue) bool {
		return issue.Status == status.Answered || issue.Status == status.Guidance
	})
}

// Only server-generated failures collapse. Preserve the author's verified
// clarifications, concrete evidence gaps and advice in their original order.
func partialAnswer(checked []Issue) ([]Issue, int) {
	visible := make([]Issue, 0, len(checked))
	for _, item := range checked {
		if item.withheld == "" {
			visible = append(visible, item)
		}
	}
	omitted := len(checked) - len(visible)
	if omitted == 0 {
		return visible, 0
	}
	if len(visible) == 0 {
		return checked[:1], omitted
	}
	return append(visible, Issue{
		notice: true, Status: status.InsufficientEvidence, CitationIDs: []string{},
		Text: "另有 " + strconv.Itoa(omitted) + " 项判断未能核实，已省略。",
	}), omitted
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
	f.draftPlan = data.estimate(f.service.limits)
	f.draftReads = len(f.state.read) + len(f.state.opened)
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
