package consultation

import (
	"context"
	"strings"
	"testing"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func reports(messages ...string) []Turn {
	turns := []Turn{}
	for _, message := range messages {
		turns = append(turns, Turn{Message: message, Result: Result{Route: RouteAgent, Status: status.RetrievalOnly}})
	}
	return turns
}

func TestAgentChoosesConditionalAdvice(t *testing.T) {
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		for _, d := range req.Tools {
			if d.Name == "signal_danger" {
				t.Fatal("domain-specific routing")
			}
		}
		return invoke("reply", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"请先确认现在是否安全。","citation_ids":[]}]}`), nil
	})
	r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).Run(t.Context(), Input{Message: "他们来了"}, reports("对方恐吓我"))
	if r.SafetyNotice != "" || len(r.Issues) != 1 || r.Issues[0].Text != "请先确认现在是否安全。" {
		t.Fatal(r)
	}
}

func TestMatterSourceAndIsolation(t *testing.T) {
	h := reports("房东不退押金，邮箱 test@example.com", "更正，押金是300元")
	h[1].MessageID = "correction"
	h[1].Result.note = "更正了金额"
	m := buildMatter("昨天", h)
	if m.Events[1].Source != "correction" || strings.Contains(m.Events[0].Text, "example.com") || m.Note != "更正了金额" {
		t.Fatal(m)
	}
}

func TestOutageDoesNotClassifyTranscript(t *testing.T) {
	history := reports("被人尾随", "已经报警", "在等回复", "还没消息", "已经留好记录", "怎么办", "那怎么办", "我需要建议")
	service := New(nil, nil, agent.DefaultLimits(), nil)
	var first Part
	stream := NewEmitter("danger", func(seq int64, part Part) {
		if seq == 1 {
			first = part
		}
	})
	result, code := service.RunWithEvents(t.Context(), Input{Message: "他们来了"}, history, stream)
	if code != status.ModelUnavailable || first.Stage == "safety" || result.SafetyNotice != "" {
		t.Fatal(result, first)
	}
}
