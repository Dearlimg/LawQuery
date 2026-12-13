package consultation

import (
	"LawQuery/internal/status"
	"strings"
	"testing"
)

func TestAnswerFeedback(t *testing.T) {
	const original = "公司拖欠工资，我可以怎么处理？"
	h := []Turn{{Message: original, Result: Result{Route: RouteAgent}}}
	for _, msg := range []string{"你给我说人话", "你的输出好像有问题"} {
		turn := modelTurn(msg, h, nil, nil)
		if turn.Question.Content != msg || turn.History[0][0].Content != original {
			t.Fatal(turn)
		}
		h = append(h, Turn{Message: msg, Result: Result{Route: RouteAgent}})
	}
	const next = "说人话，投诉收费吗？"
	if modelTurn(next, h, nil, nil).Question.Content != next {
		t.Fatal(next)
	}
	for _, gap := range []string{"inspection_fee", "location"} {
		s := runState{question: original, read: map[string]bool{"doc": true}}
		args := []byte(`{"issues":[{"status":"insufficient_evidence","gap":"` + gap + `"}]}`)
		if _, err := s.submit(t.Context(), args); err == nil {
			t.Fatal("expected correction")
		}
		raw, err := s.submit(t.Context(), args)
		if err != nil || !strings.Contains(string(raw), gapLabels[gap]) || !strings.Contains(string(raw), string(status.InsufficientEvidence)) {
			t.Fatal(string(raw), err)
		}
	}
}
