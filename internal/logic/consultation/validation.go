package consultation

import (
	"log/slog"

	"LawQuery/internal/status"
)

// One audit per consultation. Never put draft text, quotes, IDs supplied by
// the model, user facts, URLs or raw provider errors into diagnostic fields.
type validationAudit struct {
	logger       *slog.Logger
	runID, phase string
	withheld     int
}

func (a *validationAudit) setPhase(phase string) {
	if a != nil {
		a.phase = phase
	}
}

func (a *validationAudit) record(index int, rule string, count int, quotes ...int) {
	if a == nil {
		return
	}
	if a.logger != nil {
		n := 0
		if len(quotes) > 0 {
			n = quotes[0]
		}
		a.logger.Info(
			"consultation validation",
			"run_id", a.runID, "phase", a.phase, "issue_index", index,
			"validation_rule", rule, "citation_count", count, "quote_count", n,
		)
	}
}

func (a *validationAudit) coverage(expected, checked int, whole string) {
	if a == nil || a.logger == nil {
		return
	}
	if whole == "" {
		whole = wholeUnchecked
	}
	a.logger.Info("consultation review coverage", "run_id", a.runID, "phase", "review",
		"expected_count", expected, "checked_count", checked, "whole", whole)
}

func (a *validationAudit) finish(result Result, candidates int) {
	if a == nil || a.logger == nil {
		return
	}
	issues := result.Issues
	citations := len(result.Citations)
	if result.Status == status.RetrievalOnly {
		citations = 0
	}
	var answered, guidance, gaps int
	for _, i := range issues {
		switch i.Status {
		case status.Answered:
			answered++
		case status.Guidance:
			guidance++
		case status.InsufficientEvidence, status.NeedsReview:
			gaps++
		}
	}
	a.logger.Info(
		"consultation result",
		"run_id", a.runID, "issue_count", len(issues), "answered_count", answered,
		"guidance_count", guidance, "withheld_count", a.withheld,
		"evidence_gap_count", gaps, "citation_count", citations, "candidate_count", candidates,
	)
}
