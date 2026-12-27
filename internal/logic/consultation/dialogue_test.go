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

func TestHistoryKeepsBothSides(t *testing.T) {
	h := reports("帮我写一个冒泡排序")
	h[0].Result = Result{Route: RouteAgent, Status: status.OutOfScope, Issues: []Issue{{Status: status.OutOfScope, Text: "已拒答"}}}
	for _, q := range []string{"如果老板打我怎么班", "你记得我的每个提问的问题吗"} {
		history := modelTurn(q, h, nil, nil).History
		if len(history) != 1 || len(history[0]) != 2 || history[0][1].Role != agent.RoleAssistant || !strings.Contains(history[0][1].Content, "已拒答") {
			t.Errorf("lost reply %v", history)
		}
	}
}

func TestNoAutomaticAlarmFromTranscript(t *testing.T) {
	svc := New(modelFunc(func(_ context.Context, _ agent.Request) (agent.Response, error) {
		return invoke("memory", submitAnswer, `{"issues":[{"status":"out_of_scope","text":"问过假设情形","citation_ids":[]}]}`), nil
	}), &corpusFixture{}, agent.DefaultLimits(), nil)
	r, _ := svc.Run(t.Context(), Input{Message: "你记得我问过什么吗"}, reports("如果老板打我怎么班"))
	if r.SafetyNotice != "" {
		t.Fatal(r.SafetyNotice)
	}
}

func TestRecoverIndependentSteps(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{
		{ID: "a", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: "可以申请仲裁。应当提交申请书。"},
		{ID: "b", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: "由劳动合同履行地管辖。"},
	}}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"劳动仲裁"}`), nil
		case 2:
			return invoke("r", getEvidence, `{"ids":["a","b"]}`), nil
		case 3:
			return invoke("d", submitAnswer, `{"issues":[{"status":"answered","text":"可以申请仲裁。","citation_ids":["a"]},{"status":"answered","text":"提交申请书和护照。","citation_ids":["a"]},{"status":"answered","text":"去履行地，保证当天受理。","citation_ids":["b"]},{"status":"insufficient_evidence","gap":"location","text":"","citation_ids":[]}]}`), nil
		case 4:
			return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"可以申请仲裁"}],"facts":[]},{"index":1,"verdict":"mixed","quotes":[],"facts":[]},{"index":2,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
		case 5:
			return invoke("fix", submitAnswer, `{"issues":[
 {"status":"answered","text":"可以申请仲裁。","citation_ids":["a"]},
 {"status":"answered","text":"应当提交申请书。","citation_ids":["a"]},
 {"status":"answered","text":"由劳动合同履行地管辖。","citation_ids":["b"]},
 {"status":"insufficient_evidence","gap":"location","text":"","citation_ids":[]}]}`), nil
		case 6:
			return invoke("v2", "review_issues", `{"whole":"passed","checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"可以申请仲裁"}],"facts":[]},{"index":1,"verdict":"rule","quotes":[{"id":"a","quote":"提交申请书"}],"facts":[]},{"index":2,"verdict":"rule","quotes":[{"id":"b","quote":"履行地管辖"}],"facts":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	r, _ := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "劳动仲裁具体怎么办"}, nil)
	if len(r.Issues) != 4 || r.Issues[1].Text != "应当提交申请书。" || r.Issues[2].Text != "由劳动合同履行地管辖。" || !strings.Contains(r.Issues[3].Text, "地址") {
		t.Fatal(r.Issues)
	}
}

func TestWorkingNoteIsNotEvidence(t *testing.T) {
	svc := New(modelFunc(func(_ context.Context, _ agent.Request) (agent.Response, error) {
		return invoke("n", submitAnswer, `{"note":"假设用户已经离职","issues":[{"status":"needs_clarification","text":"是否仍在职？","citation_ids":[]}]}`), nil
	}), &corpusFixture{}, agent.DefaultLimits(), nil)
	r, _ := svc.Run(t.Context(), Input{Message: "公司欠薪"}, nil)
	h := Turn{MessageID: "one", Message: "公司欠薪", Result: r}
	facts := AppendReport(nil, h)
	h.Result.note = ""
	for _, recent := range [][]Turn{nil, {h}} {
		m := buildMatter("下一步", RestoreHistory(facts, recent))
		if m.Note != "假设用户已经离职" || len(m.Events) != 1 || (reviewInput{Matter: m}).reported("已经离职") {
			t.Fatal(m)
		}
	}
}

func TestClarificationCannotCarryUnreviewedLaw(t *testing.T) {
	s := newRunState(nil, corpus.Snapshot{})
	items := []Issue{{Status: status.NeedsClarification, Text: "可以直接起诉，你在哪工作？"}, {Status: status.NeedsClarification, Text: "实际在哪工作？"}}
	in := s.reviewData(matterState{}, items)
	in.apply(items, judgments{Checks: []judgment{{Index: 0, Verdict: "unsupported"}, {Index: 1, Verdict: "question"}}})
	if items[0].Status == status.NeedsClarification || items[1].Status != status.NeedsClarification {
		t.Fatal(items)
	}
	if in.supported(reviewClaim{Text: "可以直接起诉", IDs: []string{"a"}}, judgment{Verdict: "question"}) {
		t.Fatal("legal conclusion bypassed evidence")
	}
}

func TestRepairMaySearchAfterClarification(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{{ID: "law", DocumentType: corpus.DocumentStatute, Excerpt: "当事人可以申请调解。"}}}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("bad", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"必须诉讼，你要起诉吗？","citation_ids":[]}]}`), nil
		case 2:
			return invoke("r", "review_issues", `{"checks":[{"index":0,"verdict":"mixed","reason":"未核对是否必须诉讼","quotes":[],"facts":[]}]}`), nil
		case 3:
			if !strings.Contains(req.Messages[len(req.Messages)-1].Content, "未核对是否必须诉讼") {
				t.Fatal("no feedback")
			}
			return invoke("s", searchStatutes, `{"query":"调解"}`), nil
		case 4:
			return invoke("g", getEvidence, `{"id":"law"}`), nil
		case 5:
			return invoke("fix", submitAnswer, `{"issues":[{"status":"answered","text":"可申请调解。","citation_ids":["law"]},{"status":"needs_clarification","text":"有书面约定吗？","citation_ids":[]}]}`), nil
		case 6:
			if strings.Contains(req.Messages[1].Content, "必须诉讼") {
				t.Fatal("draft leaked")
			}
			return invoke("v", "review_issues", `{"whole":"passed","checks":[{"index":0,"verdict":"rule","quotes":[{"id":"law","quote":"可以申请调解"}],"facts":[]},{"index":1,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	r, _ := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "合同纠纷怎么解决"}, nil)
	if len(r.Issues) != 2 || len(r.Citations) != 1 || r.Issues[1].Text != "有书面约定吗？" {
		t.Fatal(r.Issues)
	}
}

func includes(text string, words ...string) bool {
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(text, w) })
}

func TestRepairRetainsValidStepsWhenOtherCitationInvalid(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{{ID: "a", DocumentType: corpus.DocumentStatute, Excerpt: "可以申请调解。"}}}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"调解"}`), nil
		case 2:
			return invoke("g", getEvidence, `{"id":"a"}`), nil
		case 3:
			return invoke("d", submitAnswer, `{"issues":[{"status":"answered","text":"可以调解，一定成功。","citation_ids":["a"]}]}`), nil
		case 4:
			return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
		case 5:
			return invoke("fix", submitAnswer, `{"issues":[{"status":"answered","text":"可以申请调解。","citation_ids":["a"]},{"status":"answered","text":"必须先投诉","citation_ids":["invalid"]}]}`), nil
		case 6:
			if strings.Contains(req.Messages[1].Content, "必须先投诉") {
				t.Fatal("unverified claim")
			}
			return invoke("v2", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"申请调解"}],"facts":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	limits := agent.DefaultLimits()
	limits.ModelCalls = 6
	r, _ := New(model, source, limits, nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "怎么调解"}, nil)
	if calls != 6 || len(r.Issues) != 2 || r.Issues[0].Text != "可以申请调解。" || r.Issues[1].Status != status.InsufficientEvidence || strings.Contains(r.Issues[1].Text, "必须先投诉") {
		t.Fatal(calls, r.Issues)
	}
}
