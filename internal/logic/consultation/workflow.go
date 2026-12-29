package consultation

import (
	"context"
	"slices"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

// One lifecycle per consultation. Investigation and revision both leave
// tool selection to the agent. Only a checked final submission may publish.
type phase string

const (
	prepare     phase = ""
	investigate phase = "investigate"
	validate    phase = "validate"
	revise      phase = "revise"
	finalize    phase = "finalize"
)

type workflow struct {
	phase         phase
	submitted     bool
	attempts      int
	approvedFinal bool
	audit         *validationAudit
}

func (w *workflow) move(next phase) {
	if w.phase == next || w.phase == finalize {
		return
	}
	from := w.phase
	if from == prepare {
		from = "prepare"
	}
	w.phase = next
	if a := w.audit; a != nil && a.logger != nil {
		a.logger.Info("consultation workflow", "run_id", a.runID, "from", from, "to", next, "attempts", w.attempts)
	}
}

// Even if a runner reports success, never expose an unverified draft.
func (w *workflow) finish(reason status.Code) status.Code {
	if reason == status.Completed && (!w.approvedFinal || w.phase != validate) {
		reason = status.TerminalRejected
	}
	w.move(finalize)
	return reason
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
		if e.Kind == agent.EventTool && e.Code == status.OK && f.phase == revise {
			switch e.Tool {
			case searchStatutes, lookupStatute, getEvidence, searchCases, "web_search", openPage:
				f.move(investigate)
			}
		}
		if e.Kind != agent.EventTool || (e.Tool != submitAnswer && e.Tool != "review_answer") {
			return
		}
		if e.Code != status.OK || e.Tool == "review_answer" {
			f.move(revise)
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
