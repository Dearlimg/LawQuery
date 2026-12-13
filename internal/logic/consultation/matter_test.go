package consultation

import (
	"context"
	"slices"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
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

func TestMatterProgression(t *testing.T) {
	for _, origin := range []string{"单位拖欠工资", "房东不退押金", "我准备离婚"} {
		prior := reports(origin, "对方发短信恐吓我", "我要的是建议")
		state := buildMatter("他们来了", prior)
		if state.Risk != "immediate" || !slices.Equal(state.Focus, []string{"injury"}) ||
			len(state.Events) != 2 || state.Events[0].Text != origin {
			t.Fatal(state)
		}
		prior = append(prior, reports("他们来了", "我已经安全了")...)
		if buildMatter("接下来怎么做", prior).needsSafety() {
			t.Fatal("stale alarm")
		}
		if !buildMatter("对方又堵在家门口", prior).needsSafety() {
			t.Fatal("missed renewed danger")
		}
		changed := buildMatter("另一个问题，遗产如何分配", prior)
		if changed.needsSafety() || len(changed.Events) > 0 || !slices.Equal(changed.Focus, []string{"inheritance"}) {
			t.Fatal(changed)
		}
	}
	for _, q := range []string{"他们来了", "他威胁我要起诉", "他没有威胁我", "我没有被打", "对方威胁我涨租"} {
		if buildMatter(q, nil).needsSafety() {
			t.Errorf("false alarm %s", q)
		}
	}
}

func TestMatterSourceAndIsolation(t *testing.T) {
	prior := reports("房东不退押金，邮箱 test@example.com", "押金是100元", "更正，押金是300元")
	prior[2].MessageID = "correction"
	prior[2].Result.Issues = []Issue{{Status: status.Answered, Text: "他威胁我"}, {Status: status.NeedsClarification, Text: "签订日期？"}}
	m := buildMatter("昨天", prior)
	if m.needsSafety() || !slices.Equal(m.Focus, []string{"rental"}) || m.Pending != "签订日期？" {
		t.Fatal(m)
	}
	if !m.Events[2].Correction || m.Events[2].Source != "correction" || strings.Contains(m.Events[0].Text, "example.com") {
		t.Fatal(m.Events)
	}
	ctx := WithPreparedRun(t.Context(), PreparedRun{Facts: []Fact{{Text: "旧事项记忆"}}})
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		for _, msg := range req.Messages {
			if strings.Contains(msg.Content, "旧事项记忆") || strings.Contains(msg.Content, "押金是300元") {
				t.Fatal("unrelated facts entered new matter")
			}
		}
		return invoke("ask", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"何时订立？","citation_ids":[]}]}`), nil
	})
	New(model, &corpusFixture{}, agent.DefaultLimits(), nil).Run(ctx, Input{Message: "劳动合同何时生效"}, prior)
}

func TestDangerWithoutModelAndBeyondRecentHistory(t *testing.T) {
	history := reports("被人尾随", "已经报警", "在等回复", "还没消息", "已经留好记录", "怎么办", "那怎么办", "我需要建议")
	service := New(nil, nil, agent.DefaultLimits(), nil)
	var first Part
	stream := NewEmitter("danger", func(seq int64, part Part) {
		if seq == 1 {
			first = part
		}
	})
	result, code := service.RunWithEvents(t.Context(), Input{Message: "他们来了"}, history, stream)
	if code != status.ModelUnavailable || first.Stage != "safety" || first.Label != result.SafetyNotice || !strings.Contains(first.Label, "110") {
		t.Fatal(result, first)
	}
	s := newRunState(nil, corpus.Snapshot{})
	s.topics = buildMatter("他派人威胁我", reports("公司拖欠工资", "他打了我")).Focus
	if !slices.Equal(s.searchTopics("用人单位对我进行恐吓"), []string{"injury"}) {
		t.Fatal(s.topics)
	}
}
