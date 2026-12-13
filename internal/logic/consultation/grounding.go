package consultation

import (
	"slices"
	"strings"

	"LawQuery/internal/status"
)

func includes(text string, words ...string) bool {
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(text, w) })
}

func (s *runState) cleanAnswer(a *submittedAnswer) {
	seen := map[string]bool{}
	kept := a.Issues[:0]
	for _, issue := range a.Issues {
		if issue.Status == status.InsufficientEvidence || issue.Status == status.NeedsReview {
			if issue.Text == mixedNotice || issue.Text == unsupportedNotice || issue.Text == uncheckedNotice {
				issue.Text = s.missing("law")
			}
			key := string(issue.Status) + "/" + issue.Topic + "/" + issue.Text
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		kept = append(kept, issue)
	}
	a.Issues = kept
}
