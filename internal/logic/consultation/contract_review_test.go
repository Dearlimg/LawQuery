package consultation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestMixedContractWithClarification(t *testing.T) {
	const question = "对方签了合同却未履约，我该怎么办？"
	source := &corpusFixture{found: []corpus.Citation{{
		ID: "a", Topic: "contract", DocumentType: corpus.DocumentStatute, Excerpt: "当事人一方不履行合同义务，应当承担违约责任。",
	}}}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"合同违约"}`), nil
		case 2:
			return invoke("r", getEvidence, `{"id":"a"}`), nil
		case 3:
			return invoke("d", submitAnswer, `{"issues":[
 {"status":"answered","text":"不履约应承担违约责任，必须先催告。","citation_ids":["a"]},
 {"status":"needs_clarification","text":"签的是什么合同？","citation_ids":[]}]}`), nil
		case 4:
			return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"mixed","quotes":[],"facts":[]},{"index":1,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		case 5:
			return invoke("fix", submitAnswer, `{"issues":[
 {"status":"answered","text":"如果一方不履行合同义务，应承担违约责任。","citation_ids":["a"]},{"status":"needs_clarification","text":"签的是什么合同？","citation_ids":[]}]}`), nil
		case 6:
			return invoke("v2", "review_issues", `{"whole":"passed","checks":[
 {"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"应当承担违约责任"}],"proof":["a","a"],"facts":[]},{"index":1,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		}
		if calls == 7 {
			var contextText string
			for _, msg := range req.Messages {
				contextText += msg.Content
			}
			if !strings.Contains(contextText, question) || !strings.Contains(contextText, "[已隐去]") || strings.Contains(contextText, "demo@") {
				t.Fatal("missing or unredacted history")
			}
			if req.Messages[len(req.Messages)-1].Content != "你知道有关我的那些信息" {
				t.Fatal("lost latest question")
			}
			return invoke("memory", submitAnswer, `{"issues":[{"status":"out_of_scope","text":"你问过对方签了合同却未履约，我该怎么办？","citation_ids":[]}]}`), nil
		}
		if calls == 8 {
			var batch reviewInput
			payload := req.Messages[len(req.Messages)-1].Content
			if err := json.Unmarshal([]byte(payload), &batch); err != nil {
				t.Fatal(err)
			}
			if len(batch.Recent) != 1 || !strings.Contains(batch.Recent[0].Assistant, "违约责任") {
				t.Fatal("missing prior discussion")
			}
			if batch.reported("违约责任") || strings.Contains(payload, "邮箱") {
				t.Fatal("prior reply used as fact or standalone memory leaked")
			}
			return invoke("revise", "review_issues", `{"checks":[
				{"index":0,"verdict":"unrelated","reason":"概括已知情况和未确认事项","quotes":[],"facts":[]}
			]}`), nil
		}
		if calls == 9 {
			if !strings.Contains(req.Messages[len(req.Messages)-1].Content, "概括已知情况") {
				t.Fatal("missing feedback on task completion")
			}
			return invoke("recap", submitAnswer, `{"issues":[
				{"status":"guidance","text":"你提到对方签了合同却未履约，合同类型还没确认。","citation_ids":[]}
			]}`), nil
		}
		if calls == 10 {
			return invoke("memory-check", "review_issues", `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		}
		t.Fatal("unexpected model call")
		return agent.Response{}, nil
	})
	svc := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview()
	r, _ := svc.Run(t.Context(), Input{Message: question}, nil)
	if r.Status != status.Answered || len(r.Citations) != 1 || len(r.Issues) != 2 ||
		strings.Contains(r.Issues[0].Text, "催告") || r.Issues[1].Status != status.NeedsClarification {
		t.Fatal(calls, r)
	}
	history := []Turn{{Message: question, Result: r}}
	ctx := WithPreparedRun(t.Context(), PreparedRun{Facts: []Fact{{Text: "邮箱 demo@example.com"}}})
	summary, _ := svc.Run(ctx, Input{Message: "你知道有关我的那些信息"}, history)
	text := summary.Issues[0].Text
	if summary.Status != status.Guidance || !strings.Contains(text, "合同类型还没确认") ||
		includes(text, "违约责任", "demo@") || len(summary.Citations) != 0 || calls != 10 || source.searches != 1 {
		t.Fatal(summary)
	}
}
