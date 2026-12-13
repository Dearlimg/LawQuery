package consultation

import (
	"regexp"

	"LawQuery/internal/status"
)

var numericTerm = regexp.MustCompile("[0-9零一二三四五六七八九十百两]+(?:个?月|天|日|年|周|元|倍|%)")

const maxSummaryReports = 24

// AppendReport keeps a bounded, chronological record of user statements. Reuse
// the same matter boundaries as the prompt and review, including implicit switches.
func AppendReport(facts []Fact, turn Turn) []Fact {
	if turn.MessageID == "" || turn.Result.Route != RouteAgent || turn.Result.Status == status.Cancelled || isFeedback(turn.Message) {
		return facts
	}
	var m matterState
	for i, f := range facts {
		m.advance(f.Text, i)
	}
	m.advance(turn.Message, len(facts))
	facts = append(facts[m.start:], Fact{MessageID: turn.MessageID, Text: shortReport(turn.Message)})
	return compactReports(facts, maxSummaryReports, "", func(f Fact) string { return f.Text })
}

// RestoreHistory puts older reports before the overlapping window of full
// exchanges. Explicitly saved memories are separate and never become events.
func RestoreHistory(facts []Fact, recent []Turn) []Turn {
	seen := make(map[string]bool, len(recent))
	for _, t := range recent {
		seen[t.MessageID] = true
	}
	history := make([]Turn, 0, len(facts)+len(recent))
	for _, f := range facts {
		if f.MessageID == "" || seen[f.MessageID] {
			continue
		}
		seen[f.MessageID] = true
		history = append(history, Turn{MessageID: f.MessageID, Message: f.Text, Result: Result{Route: RouteAgent}})
	}
	return append(history, recent...)
}

// Pin the origin, recent context and the last report of each kind. Preserve
// source order so corrections and changes in safety are replayed in sequence.
func compactReports[T any](reports []T, limit int, question string, text func(T) string) []T {
	n := len(reports)
	if n <= limit {
		return reports
	}
	keep := map[int]bool{0: true, n - 1: true, n - 2: true}
	// Select one extra report by shared phrases, preferring newer statements
	// on ties. Only prompt construction has a question, never persistent storage.
	if question != "" {
		terms := phrases(question)
		best, matchIndex := 0, 0
		for i := n - 1; i >= 0; i-- {
			score := 0
			for term := range phrases(text(reports[i])) {
				if terms[term] {
					score++
				}
			}
			if score > best {
				best = score
				matchIndex = i
			}
		}
		if best > 0 {
			keep[matchIndex] = true
		}
	}
	for _, match := range []func(string) bool{
		correction.MatchString,
		func(s string) bool { return danger.MatchString(s) || escalation.MatchString(s) },
		safeNow.MatchString,
		workLocation.MatchString,
		numericTerm.MatchString,
		func(s string) bool {
			return includes(s, "通知", "签订", "签了", "已提交", "已收到", "已申请", "已支付", "已离职")
		},
	} {
		if len(keep) >= limit {
			break
		}
		for i := n - 1; i >= 0; i-- {
			if match(text(reports[i])) {
				keep[i] = true
				break
			}
		}
	}
	for i := n - 1; len(keep) < limit; i-- {
		keep[i] = true
	}
	selected := make([]T, 0, limit)
	for i, r := range reports {
		if keep[i] {
			selected = append(selected, r)
		}
	}
	return selected
}

func phrases(text string) map[string]bool {
	const width = 3
	runes := []rune(text)
	terms := make(map[string]bool)
	for i := width; i <= len(runes); i++ {
		terms[string(runes[i-width:i])] = true
	}
	return terms
}
