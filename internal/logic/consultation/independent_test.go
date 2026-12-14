package consultation

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/officialweb"
)

func TestIndependentConclusions(t *testing.T) {
	for _, extra := range []string{"具体要带身份证原件还是复印件、份数，法规没有规定。", "必须携带复印件。", "办理需要支付100元。"} {
		t.Run(extra, func(t *testing.T) {
			source := &corpusFixture{found: []corpus.Citation{{ID: "a", Topic: "rental", DocumentType: corpus.DocumentStatute, Excerpt: "当事人可以申请调解。"}}}
			var logs strings.Builder
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				switch calls {
				case 1:
					return invoke("s", searchStatutes, `{"query":"租房调解"}`), nil
				case 2:
					return invoke("r", getEvidence, `{"id":"a"}`), nil
				case 3:
					return invoke("d", submitAnswer, `{"issues":[{"status":"answered","text":"可以申请调解。`+extra+`","citation_ids":["a"]}]}`), nil
				case 4:
					if req.Tools[0].Name != "review_issues" || !strings.Contains(req.Messages[1].Content, extra) {
						t.Fatal("expected independent review")
					}
					return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
				case 5:
					if !strings.Contains(exchangeText(req), extra) || !strings.Contains(req.Messages[len(req.Messages)-1].Content, "mixed") {
						t.Fatal(req.Messages)
					}
					return invoke("fix", submitAnswer, `{"issues":[{"status":"answered","text":"可以申请调解。","citation_ids":["a"]}]}`), nil
				case 6:
					return invoke("v1", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"虚构摘录"}],"facts":[]}]}`), nil
				case 7:
					return invoke("v2", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"申请调解"}],"facts":[]}]}`), nil
				}
				t.Fatal("unexpected retry")
				return agent.Response{}, nil
			})
			svc := New(model, source, agent.DefaultLimits(), slog.New(slog.NewTextHandler(&logs, nil))).WithApplicabilityReview()
			r, _ := svc.Run(t.Context(), Input{Message: "租房押金纠纷如何调解？"}, nil)
			if r.Status != status.Answered || r.Issues[0].Text != "可以申请调解。" || len(r.Citations) != 1 || calls != 7 {
				t.Fatal(r)
			}
			for _, term := range []string{"quote_mismatch", "mixed", "accepted", "answered_count=1"} {
				if !strings.Contains(logs.String(), term) {
					t.Error(term)
				}
			}
			if strings.Contains(logs.String(), "调解") || strings.Contains(logs.String(), "虚构摘录") {
				t.Error("sensitive log")
			}
		})
	}
}

func TestDocumentFollowups(t *testing.T) {
	for _, q := range []string{"我要携带什么证件？", "需要准备哪些证明材料", "要带什么证件", "我得提交哪些材料？"} {
		if turn := modelTurn(q, []Turn{{Message: "公司欠薪", Result: Result{Route: RouteAgent}}}, nil, nil); turn.Question.Content != q || len(turn.History) == 0 {
			t.Error(q)
		}
	}
}

func TestRepairReceivesIndexedFeedback(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{
		{ID: "a", Topic: "rental", DocumentType: corpus.DocumentStatute, Excerpt: "当事人可以申请调解。"},
		{ID: "b", Topic: "rental", DocumentType: corpus.DocumentStatute, Excerpt: "当事人可以提起诉讼。"},
	}}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"租房调解"}`), nil
		case 2:
			return invoke("r", getEvidence, `{"ids":["a","b"]}`), nil
		case 3:
			return invoke("d", submitAnswer, `{"issues":[{"status":"answered","text":"可以申请调解。","citation_ids":["a"]},{"status":"answered","text":"可以在30日内起诉。","citation_ids":["b"]}]}`), nil
		case 4:
			return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"申请调解"}],"facts":[]},{"index":1,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
		case 5:
			payload := exchangeText(req)
			if !includes(payload, "30日") || !strings.Contains(payload, "提起诉讼") || !strings.Contains(payload, "mixed") || !strings.Contains(payload, "findings") {
				t.Fatal(payload)
			}
			return invoke("fix", submitAnswer, `{"issues":[{"status":"answered","text":"可以申请调解。","citation_ids":["a"]},{"status":"answered","text":"可以起诉。","citation_ids":["b"]}]}`), nil
		case 6:
			return invoke("v2", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"申请调解"}],"facts":[]},{"index":1,"verdict":"rule","quotes":[{"id":"b","quote":"提起诉讼"}],"facts":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	svc := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview()
	r, _ := svc.Run(t.Context(), Input{Message: "租房押金纠纷如何处理？"}, nil)
	if len(r.Issues) != 2 || len(r.Citations) != 2 || r.Issues[0].Text != "可以申请调解。" || r.Issues[1].Text != "可以起诉。" {
		t.Fatal(r.Issues)
	}
}

func TestReviewCoverageBySource(t *testing.T) {
	in := reviewInput{Statutes: map[string]candidate{"a": {Excerpt: "申请应提交书面材料。可以口头申请。"}, "b": {Excerpt: "应予登记。"}}}
	j := judgment{Verdict: "rule", Quotes: []passageQuote{{ID: "a", Quote: "书面材料"}, {ID: "a", Quote: "口头申请"}}}
	claim := reviewClaim{IDs: []string{"a"}}
	if !in.supported(claim, j) {
		t.Error("distinct valid excerpts of one source")
	}
	claim.IDs = append(claim.IDs, "b")
	if in.supported(claim, j) {
		t.Error("missing source")
	}
	j.Quotes = append(j.Quotes, passageQuote{ID: "b", Quote: "应予登记"})
	if !in.supported(claim, j) {
		t.Error("complete coverage")
	}
	j.Quotes[1].Quote = "伪造内容"
	if in.supported(claim, j) {
		t.Error("bad extra excerpt")
	}
}

func TestWebAudit(t *testing.T) {
	var logs strings.Builder
	s := newRunState(nil, corpus.Snapshot{})
	s.web = officialweb.New("")
	s.audit = &validationAudit{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	_, err := s.webSearch(t.Context(), []byte(`{"subject":"劳动仲裁办事指南","region":"全国"}`))
	if err != nil || !strings.Contains(logs.String(), "outcome=no_page") || !strings.Contains(logs.String(), "result_count=0") || strings.Contains(logs.String(), "劳动仲裁") {
		t.Error(err, logs.String())
	}
}
