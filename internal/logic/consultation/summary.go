package consultation

import "LawQuery/internal/status"

const maxSummaryReports = 24

// Keep bounded source records, independent of domain or inferred intent.
func AppendReport(facts []Fact, turn Turn) []Fact {
	if turn.MessageID == "" || turn.Result.Route != RouteAgent || turn.Result.Status == status.Cancelled {
		return facts
	}
	facts = append(facts, Fact{MessageID: turn.MessageID, Text: shortReport(turn.Message), Note: turn.Result.note})
	return compactReports(facts, maxSummaryReports, func(f Fact) string { return f.Text })
}

// RestoreHistory puts older reports before the overlapping window of full
// exchanges. Explicitly saved memories are separate and never become events.
func RestoreHistory(facts []Fact, recent []Turn) []Turn {
	seen := make(map[string]bool, len(recent))
	for _, t := range recent {
		seen[t.MessageID] = true
	}
	recent = append([]Turn(nil), recent...)
	history := make([]Turn, 0, len(facts)+len(recent))
	for _, f := range facts {
		if seen[f.MessageID] && f.Note != "" {
			for i := range recent {
				if recent[i].MessageID == f.MessageID {
					recent[i].Result.note = f.Note
				}
			}
		}
		if f.MessageID == "" || seen[f.MessageID] {
			continue
		}
		seen[f.MessageID] = true
		history = append(history, Turn{summaryOnly: true, MessageID: f.MessageID, Message: f.Text, Result: Result{Route: RouteAgent, note: f.Note}})
	}
	return append(history, recent...)
}

// Under pressure retain the origin and the newest distinct reports.
func compactReports[T any](reports []T, limit int, text func(T) string) []T {
	if len(reports) <= limit {
		return reports
	}
	seen := map[string]bool{}
	keep := map[int]bool{0: true}
	for i := len(reports) - 1; i > 0 && len(keep) < limit; i-- {
		key := text(reports[i])
		if !seen[key] {
			keep[i] = true
			seen[key] = true
		}
	}
	out := make([]T, 0, len(keep))
	for i, r := range reports {
		if keep[i] {
			out = append(out, r)
		}
	}
	return out
}
