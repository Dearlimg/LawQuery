package consultation

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/officialweb"
)

func TestActivityStreamAndStoredProcess(t *testing.T) {
	// A non-streaming model still produces live activities.
	responses := []agent.Response{
		invoke("private-id", searchStatutes, `{"query":"工资 13800138000"}`),
		invoke("read", getEvidence, `{"ids":["source-1"]}`),
		invoke("web", "web_search", `{"subject":"劳动仲裁办事指南","region":"全国"}`),
		invoke("bad", getEvidence, `{"id":"untrusted-id"}`),
		invoke("end", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"请补充","citation_ids":[]}]}`),
		invoke("check", "review_issues", `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`),
	}
	model := modelFunc(func(context.Context, agent.Request) (agent.Response, error) {
		next := responses[0]
		responses = responses[1:]
		return next, nil
	})
	service := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).
		WithWeb(officialweb.New("")).WithApplicabilityReview()
	events := []*Activity{}
	var query string
	emitter := NewEmitter("", func(_ int64, part Part) {
		switch part.Type {
		case PartActivity:
			events = append(events, part.Activity)
		case PartRetrievalStart:
			query = part.Query
		}
	})
	result, code := service.RunWithEvents(t.Context(), Input{Message: "工资"}, nil, emitter)
	if code != status.OK || result.Process == nil || len(result.Process.Steps) != 10 {
		t.Fatalf("unexpected outcome %s %+v", code, result.Process)
	}
	steps := result.Process.Steps
	if query != "工资 [已隐去]" || len(steps[1].Hits) != 1 || !reflect.DeepEqual(steps[1].Hits, steps[3].Hits) {
		t.Fatal(query, steps)
	}
	if steps[5].State != "unavailable" || steps[5].Scope != "全国 · 劳动仲裁办事指南" {
		t.Fatal(steps[5])
	}
	if steps[7].State != StateFailed || len(steps[7].Hits) != 0 || steps[9].Summary != "1 段通过复核" {
		t.Fatal(steps)
	}
	// Start frames must remain immutable even when a consumer reads them late.
	last := map[int]Activity{}
	for _, step := range events {
		if _, ok := last[step.Index]; !ok && step.State != StateRunning {
			t.Fatalf("missing start %+v", step)
		}
		last[step.Index] = *step
	}
	for i, step := range steps {
		if step.Index != i || step.State == StateRunning || !reflect.DeepEqual(step, last[i]) {
			t.Fatal(step, last[i])
		}
	}
	raw, err := json.Marshal(result.Process)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"工资", "13800138000", "private-id", "untrusted-id", "合成测试内容", "请补充"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("stored private content: %s", forbidden)
		}
	}
}

func TestActivityCancellationAndUnknownTool(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	model := modelFunc(func(context.Context, agent.Request) (agent.Response, error) {
		cancel()
		return agent.Response{}, context.Canceled
	})
	result, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).Run(ctx, Input{Message: "停止"}, nil)
	if result.Process != nil || result.Status != status.Cancelled {
		t.Fatal(result)
	}
	var state runState
	state.observeActivity(agent.Event{Kind: agent.EventToolStart, Tool: "untrusted-name"})
	state.observeActivity(agent.Event{Kind: agent.EventTool, Code: status.UnknownTool})
	if step := state.process.Steps[0]; step.Kind != "tool" || step.State != StateFailed {
		t.Fatal(step)
	}
}
