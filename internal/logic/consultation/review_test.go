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

func TestReviewRejectsInvalidAnchors(t *testing.T) {
	in := reviewInput{
		Question: "我已经书面通知对方",
		Claims:   []reviewClaim{{Index: 0, Text: "可以提出申请", IDs: []string{"a"}}},
		Statutes: map[string]candidate{
			"a": {Excerpt: "申请前应当书面通知。"},
			"b": {Excerpt: "另一个条文也提及书面通知。"},
		},
	}
	const ok = `{"index":0,"verdict":"applied","quotes":[{"id":"a","quote":"书面通知"}],"facts":["我已经书面通知"]}`
	for _, test := range []struct {
		name, checks string
		allowed      bool
	}{
		{"anchored", ok, true},
		{"wrong scope", strings.Replace(ok, "applied", "wrong_scope", 1), false},
		{"conditions", strings.Replace(ok, "applied", "missing_condition", 1), false},
		{"wrong statute", strings.Replace(ok, `"a"`, `"b"`, 1), false},
		{"fake quote", strings.Replace(ok, "书面通知", "口头通知", 1), false},
		{"fake fact", strings.Replace(ok, "我已经书面通知", "我已经送达", 1), false},
		{"missing facts", strings.Replace(ok, `"我已经书面通知"`, "", 1), false},
		{"duplicate", ok + "," + ok, false},
		{"omitted", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var checked judgments
			if err := json.Unmarshal([]byte(`{"checks":[`+test.checks+`]}`), &checked); err != nil {
				t.Fatal(err)
			}
			issues := []Issue{{Status: status.Answered, Text: "可以提出申请", CitationIDs: []string{"a"}}}
			in.apply(issues, checked)
			if (issues[0].Status == status.Answered) != test.allowed {
				t.Fatal(issues)
			}
			if !test.allowed && (len(issues[0].CitationIDs) != 0 || issues[0].Text == "可以提出申请") {
				t.Fatal("leaked unchecked claim")
			}
		})
	}
}

func TestReviewIsolatedFromDraftAndSharedBudget(t *testing.T) {
	for _, tc := range []struct{ topic, question string }{
		{"rental", "房东尚未退还租房押金"},
		{"labor", "劳动合同纠纷如何处理"},
		{"family", "离婚时如何处理"},
	} {
		t.Run(tc.topic, func(t *testing.T) {
			source := &corpusFixture{found: []corpus.Citation{
				{ID: "a", Topic: tc.topic, DocumentType: corpus.DocumentStatute, Excerpt: "当事人可以申请调解。"},
				{ID: "b", Topic: tc.topic, DocumentType: corpus.DocumentStatute, Excerpt: "提出申请应当同时符合下列条件：（一）已经通知；（二）期满未履行。"},
				{ID: "c", Topic: tc.topic, DocumentType: corpus.DocumentStatute, Excerpt: "未引用的干扰条文。"},
			}}
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				switch calls {
				case 1:
					return invoke("s", searchStatutes, `{"query":"申请调解"}`), nil
				case 2:
					return invoke("r", getEvidence, `{"ids":["a","b","c"]}`), nil
				case 3:
					return invoke("d", submitAnswer, `{"issues":[
                    {"status":"answered","text":"可以申请调解。","citation_ids":["a"]},
                    {"status":"answered","text":"通知后就一定可以申请。","citation_ids":["b"]}
                ]}`), nil
				case 4:
					if len(req.Tools) != 1 || req.Tools[0].Name != "review_issues" || len(req.Messages) != 2 {
						t.Fatal("review not isolated")
					}
					payload := req.Messages[1].Content
					if !strings.Contains(payload, tc.question) || !strings.Contains(payload, "期满未履行") || strings.Contains(payload, "干扰条文") {
						t.Fatal(payload)
					}
					return invoke("audit", "review_issues", `{"checks":[
                        {"index":1,"verdict":"missing_condition","quotes":[],"facts":[]},
                        {"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"可以申请调解"}],"facts":[]}
                    ]}`), nil
				}
				t.Fatal("unexpected model request")
				return agent.Response{}, nil
			})
			var tokens int
			emit := NewEmitter("fixture", func(_ int64, part Part) {
				if part.Type == PartFinish {
					tokens = part.Tokens
				}
				if strings.Contains(part.Delta, "一定可以") {
					t.Fatal("rejected text replayed as final")
				}
			})
			limits := agent.DefaultLimits()
			limits.ModelCalls = 4 // No repair budget; keep independently verified steps.
			svc := New(model, source, limits, nil).WithApplicabilityReview()
			r, code := svc.RunWithEvents(t.Context(), Input{Message: tc.question}, nil, emit)
			if calls != 4 || tokens != 4*64 || code != status.OK || r.Status != status.Answered ||
				len(r.Citations) != 1 || r.Citations[0].ID != "a" || len(r.Issues) != 2 ||
				r.Issues[1].Status != status.InsufficientEvidence {
				t.Fatal(calls, tokens, r, code)
			}
		})
	}
}

func TestReviewFailureWithholdsDraft(t *testing.T) {
	for _, fail := range []string{"model", "budget", "invalid"} {
		t.Run(fail, func(t *testing.T) {
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				switch calls {
				case 1:
					return invoke("s", searchStatutes, `{"query":"测试"}`), nil
				case 2:
					return invoke("r", getEvidence, `{"id":"source-1"}`), nil
				case 3:
					draft := invoke("d", submitAnswer, `{"issues":[{"status":"answered","text":"未经确认","citation_ids":["source-1"]}]}`)
					if fail == "budget" {
						draft.TotalTokens = agent.DefaultLimits().Tokens - 150
					}
					return draft, nil
				default:
					if fail == "invalid" {
						return invoke("bad", "review_issues", `{"checks":[]}`), nil
					}
					return agent.Response{}, context.DeadlineExceeded
				}
			})
			svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview()
			r, _ := svc.Run(t.Context(), Input{Message: "测试"}, nil)
			if fail == "invalid" {
				if calls != 6 || r.Status != status.NeedsReview || r.StopReason != status.ToolCorrectionLimit {
					t.Fatal(calls, r)
				}
				if len(r.Citations) != 0 || strings.Contains(r.Issues[0].Text, "未经确认") {
					t.Fatal("unreviewed draft")
				}
				return
			}
			if r.Status != status.RetrievalOnly || strings.Contains(r.Issues[0].Text, "未经确认") || len(r.Citations) != 1 {
				t.Fatal(r)
			}
			if fail == "budget" && (calls != 3 || r.StopReason != status.TokenBudget) {
				t.Fatal(calls, r)
			}
		})
	}
}

func TestReviewKeepsCompleteSourcesAndOnlyQuotesRealConditions(t *testing.T) {
	input := reviewInput{
		Question: "现在可以申请吗？",
		Matter:   buildMatter("现在可以申请吗？", reports("我已通知", "更正，尚未通知")),
		Claims:   []reviewClaim{{Index: 0, IDs: []string{"a"}}, {Index: 1, IDs: []string{"b"}}},
		Statutes: map[string]candidate{
			"a": {ID: "a", Excerpt: "申请应当已经通知对方。"},
			"b": {ID: "b", Excerpt: strings.Repeat("长条文", 1000)},
		},
	}
	if !input.reported("我已通知") || !input.reported("尚未通知") {
		t.Fatal("reviewer needs both source statements")
	}
	limits := agent.DefaultLimits()
	limits.Tokens = 6000
	turn, sent := input.fit(limits, reviewTool().Definition)
	if len(sent) != 1 || strings.Contains(turn.Question.Content, "长条文") || !strings.Contains(turn.Question.Content, "申请应当已经通知对方。") {
		t.Fatal(sent)
	}
	items := []Issue{{Status: status.Answered}, {Status: status.Answered}}
	input.apply(items, judgments{Checks: []judgment{
		{Index: 0, Verdict: "missing_fact", Quotes: []passageQuote{{ID: "a", Quote: "已经通知对方"}}},
		{Index: 1, Verdict: "missing_condition", Quotes: []passageQuote{{ID: "a", Quote: "伪造的条件"}}},
	}})
	if items[0].Status != status.InsufficientEvidence || strings.Contains(items[0].Text, "已经通知对方") ||
		strings.Contains(items[1].Text, "伪造") || items[1].Status == status.Answered {
		t.Fatal(items)
	}
}

func TestUnsentClaimCannotBorrowReview(t *testing.T) {
	limits := agent.DefaultLimits()
	limits.Tokens = 6000
	input := reviewInput{
		Question: "申请需要什么条件？",
		Claims: []reviewClaim{
			{Index: 0, Text: "需要书面通知", IDs: []string{"a"}},
			{Index: 1, Text: "通知一次即可生效", IDs: []string{"a", "b"}},
		},
		Statutes: map[string]candidate{
			"a": {ID: "a", Excerpt: "须书面通知。"},
			"b": {ID: "b", Excerpt: strings.Repeat("未送达原文", 1000)},
		},
	}
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		if strings.Contains(req.Messages[1].Content, "通知一次即可生效") {
			t.Fatal("expected one claim")
		}
		return invoke("audit", "review_issues", `{"checks":[
            {"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"书面通知"}],"facts":[]},
            {"index":1,"verdict":"rule","quotes":[{"id":"a","quote":"书面通知"},{"id":"b","quote":"未送达原文"}],"facts":[]}
        ]}`), nil
	})
	svc := New(model, nil, limits, nil).WithApplicabilityReview()
	checked, run := svc.review(t.Context(), input, agent.Result{}, nil)
	if run.StopReason != status.Completed || len(checked.Checks) != 1 || checked.Checks[0].Index != 0 {
		t.Fatal(run.StopReason, checked)
	}
	issues := []Issue{{Status: status.Answered}, {Status: status.Answered}}
	input.apply(issues, checked)
	if issues[1].Status != status.NeedsReview || issues[0].Status != status.Answered {
		t.Fatal(issues)
	}
}
