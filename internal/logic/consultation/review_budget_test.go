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

func TestReviewElevenSourcesInBatches(t *testing.T) {
	in := reviewInput{Question: "公司拖欠工资，我可以怎么处理？", Statutes: map[string]candidate{}}
	for i, ids := range []string{"abcde", "fgh", "ij", "k"} {
		c := reviewClaim{Index: i, Text: "合成结论"}
		for _, r := range ids {
			id := string(r)
			in.Statutes[id] = candidate{ID: id, Excerpt: "合成原文。"}
			c.IDs = append(c.IDs, id)
		}
		in.Claims = append(in.Claims, c)
	}
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		var batch reviewInput
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &batch); err != nil {
			t.Fatal(err)
		}
		if len(batch.Statutes) > 6 {
			t.Fatal("oversized review", len(batch.Statutes))
		}
		var result judgments
		for _, c := range batch.Claims {
			j := judgment{Index: c.Index, Verdict: "rule", Facts: []string{}}
			for _, id := range c.IDs {
				j.Quotes = append(j.Quotes, passageQuote{ID: id, Quote: "合成原文"})
			}
			result.Checks = append(result.Checks, j)
		}
		raw, _ := json.Marshal(result)
		return invoke("review", "review_issues", string(raw)), nil
	})
	checked, usage := New(model, nil, agent.DefaultLimits(), nil).review(t.Context(), in, agent.Result{}, nil)
	if len(checked.Checks) != 4 || usage.ModelCalls != 2 || usage.ToolCalls != 2 || usage.Tokens != 128 {
		t.Fatal(checked, usage)
	}
}

func TestWageRecoveryAtBudgetBoundary(t *testing.T) {
	for _, mode := range []string{"format", "oversized", "draftLimit"} {
		t.Run(mode, func(t *testing.T) {
			source := &corpusFixture{found: []corpus.Citation{
				{ID: "a", Title: mediationLaw, Article: "9", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: "用人单位违反国家规定，拖欠或者未足额支付劳动报酬，劳动者可以向劳动行政部门投诉，劳动行政部门应当依法处理。"},
				{ID: "b", Title: "合成法规", Article: "1", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: strings.Repeat("附加条件", 950)},
			}}
			limits := agent.DefaultLimits()
			if mode == "draftLimit" {
				limits.ModelCalls = 3
			}
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				switch calls {
				case 1:
					return invoke("s", searchStatutes, `{"query":"欠薪"}`), nil
				case 2:
					return invoke("g", getEvidence, `{"id":"b"}`), nil
				case 3:
					if mode != "draftLimit" {
						resp := invoke("answer", submitAnswer, `{"issues":[{"status":"answered","text":"可以向劳动行政部门投诉并获得额外补偿。","citation_ids":["a","b"]}]}`)
						if mode == "oversized" {
							resp.TotalTokens = limits.Tokens - 12000 - 128
						}
						return resp, nil
					}
				case 4:
					if mode == "format" {
						return invoke("bad", "review_issues", `{"checks":[]}`), nil
					}
				}
				if mode == "format" && calls == 5 {
					if req.Tools[0].Name != "review_issues" || !strings.Contains(req.Messages[1].Content, "correct_example") {
						t.Fatal("missing correction in reviewer context")
					}
					return invoke("repaired", "review_issues", `{"checks":[{"index":0,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
				}
				if req.Messages[len(req.Messages)-1].Role == agent.RoleTool {
					return invoke("repair", submitAnswer, `{"issues":[{"status":"answered","text":"可以向劳动行政部门投诉。","citation_ids":["a"]}]}`), nil
				}
				if req.Tools[0].Name != "review_issues" || strings.Contains(req.Messages[1].Content, "额外补偿") {
					t.Fatal("expected isolated short review")
				}
				return invoke("ok", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"劳动者可以向劳动行政部门投诉"}],"facts":[]}]}`), nil
			})
			r, code := New(model, source, limits, nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "公司拖欠工资，我可以怎么处理？"}, nil)
			if mode != "format" {
				if code != status.OK || r.Status != status.RetrievalOnly || calls > limits.ModelCalls {
					t.Fatal(calls, r)
				}
				return
			}
			if code != status.OK || r.Status != status.Answered || r.StopReason != status.Completed || len(r.Citations) != 1 || r.Citations[0].ID != "a" || calls > limits.ModelCalls {
				t.Fatal(calls, r.Status, r.StopReason)
			}
		})
	}
}

func TestThreeSearchesElevenCitationsLastReview(t *testing.T) {
	source := &corpusFixture{}
	limits := agent.DefaultLimits()
	limits.ModelCalls = 7
	calls := 0
	model := streamModelFunc(func(_ context.Context, req agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			source.found = []corpus.Citation{
				{ID: "a", Title: mediationLaw, Article: "9", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: "用人单位违反国家规定，拖欠或者未足额支付劳动报酬，劳动者可以向劳动行政部门投诉，劳动行政部门应当依法处理。"},
				{ID: "m", Title: mediationLaw, Article: "5", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: "不愿调解、调解不成或者达成调解协议后不履行的，可以向劳动争议仲裁委员会申请仲裁；"},
			}
			return invoke("s1", searchStatutes, `{"query":"拖欠工资"}`), nil
		case 2, 3:
			source.found = nil
			ids := []string{"bcdef", "ghijk"}[calls-2]
			for _, id := range ids {
				source.found = append(source.found, corpus.Citation{ID: string(id), Title: "附加资料", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: "符合条件的可以申请先予执行。"})
			}
			return invoke(ids, searchStatutes, `{"query":"劳动争议`+ids+`"}`), nil
		case 4:
			return invoke("g1", getEvidence, `{"ids":["b","c","d","e","f"]}`), nil
		case 5:
			return invoke("g2", getEvidence, `{"ids":["g","h","i","j","k"]}`), nil
		case 6:
			resp := invoke("submit", submitAnswer, `{"issues":[
 {"status":"answered","text":"向劳动行政部门投诉最快。","citation_ids":["a","b","c","d","e"]},
 {"status":"answered","text":"仲裁的申请材料如下。","citation_ids":["f","g","h"]},
 {"status":"answered","text":"向法院申请。","citation_ids":["i","j"]},
 {"status":"answered","text":"申请先予执行。","citation_ids":["k"]}]}`)
			call := resp.Message.ToolCalls[0]
			emit(agent.Chunk{ToolCallIndex: 0, ToolCallID: call.ID, ToolName: call.Function.Name, ArgumentsDelta: call.Function.Arguments})
			return resp, nil
		case 7:
			var in reviewInput
			if err := json.Unmarshal([]byte(req.Messages[1].Content), &in); err != nil || len(in.Claims) != 2 || in.Claims[0].Text != "向劳动行政部门投诉最快。" || in.Claims[1].Index != 3 {
				t.Fatal("last review must use the actual draft", in.Claims)
			}
			return invoke("audit", "review_issues", `{"checks":[
 {"index":0,"verdict":"unsupported","quotes":[],"facts":[]},
 {"index":3,"verdict":"rule","quotes":[{"id":"k","quote":"申请先予执行"}],"facts":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	var visible string
	stream := NewEmitter("last", func(_ int64, p Part) {
		switch p.Type {
		case PartTextReset:
			visible = ""
		case PartTextDelta:
			visible += p.Delta
		}
	})
	r, code := New(model, source, limits, nil).WithApplicabilityReview().RunWithEvents(t.Context(), Input{Message: "公司拖欠工资，我可以怎么处理？"}, nil, stream)
	if code != status.OK || r.Status != status.Answered || len(r.Citations) != 1 || r.Citations[0].ID != "k" || source.searches != 3 || !strings.Contains(visible, "先予执行") || strings.Contains(visible, "仲裁") || strings.Contains(visible, "最快") {
		t.Fatal(calls, r.Status, visible)
	}
}

func TestPreserveAgentIssuesAcrossQuestions(t *testing.T) {
	for _, q := range []string{"公司拖欠工资，我可以怎么处理？", "还要哪些材料？"} {
		model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
			if req.Tools[0].Name == "review_issues" {
				return invoke("r", "review_issues", `{"whole":"passed","checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]},{"index":1,"verdict":"question","quotes":[],"facts":[]}]}`), nil
			}
			return invoke("s", submitAnswer, `{"issues":[{"status":"insufficient_evidence","text":"材料清单还要确认。","citation_ids":[]},{"status":"needs_review","text":"费用也需要核实。","citation_ids":[]}]}`), nil
		})
		r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: q}, nil)
		if len(r.Issues) != 2 || r.Issues[0].Text != "材料清单还要确认。" || r.Issues[1].Text != "费用也需要核实。" {
			t.Fatal(r)
		}
	}
}

func TestEachReviewBatchCanRepairAnchors(t *testing.T) {
	in := reviewInput{Question: "如何提交", Statutes: map[string]candidate{"a": {ID: "a", Excerpt: "书面通知。"}}, Claims: []reviewClaim{{Index: 0, Text: "需书面通知", IDs: []string{"a"}}, {Index: 1, Text: "书面通知", IDs: []string{"a"}}}}
	limits := agent.DefaultLimits()
	limits.MaxOutput = reviewTokensPerCitation
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		var batch reviewInput
		if json.Unmarshal([]byte(req.Messages[1].Content), &batch) != nil || len(batch.Claims) != 1 {
			t.Fatal("batch")
		}
		id := batch.Claims[0].Index
		quote := "书面通知"
		if calls == 2 {
			quote = "不存在"
		}
		raw, _ := json.Marshal(judgments{Checks: []judgment{{Index: id, Verdict: "rule", Quotes: []passageQuote{{ID: "a", Quote: quote}}, Facts: []string{}}}})
		return invoke("review", "review_issues", string(raw)), nil
	})
	checked, run := New(model, nil, limits, nil).review(t.Context(), in, agent.Result{}, nil)
	if len(checked.Checks) != 2 || run.ModelCalls != 3 {
		t.Fatal(checked, run)
	}
}

func TestMalformedMultiReviewCanRetry(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			return invoke("bad", "review_issues", `{"checks":[]}`), nil
		}
		return invoke("ok", "review_issues", `{"checks":[{"index":0,"verdict":"unsupported","quotes":[],"facts":[]},{"index":1,"verdict":"rule","quotes":[{"id":"b","quote":"可申请"}],"facts":[]}]}`), nil
	})
	data := reviewInput{Claims: []reviewClaim{{Index: 0, Text: "必须申请", IDs: []string{"b"}}, {Index: 1, Text: "可申请", IDs: []string{"b"}}}, Statutes: map[string]candidate{"b": {ID: "b", Excerpt: "可申请"}}}
	checked, run := New(model, nil, agent.DefaultLimits(), nil).review(t.Context(), data, agent.Result{}, nil)
	if run.ModelCalls != 2 || len(checked.Checks) != 2 {
		t.Fatal(run, checked)
	}
}

func TestMalformedJSONReviewShrinksWithoutLosingClaims(t *testing.T) {
	for _, calls := range []int{2, 3} {
		limits := agent.DefaultLimits()
		limits.ModelCalls = calls
		attempted := 0
		m := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
			attempted++
			var shown reviewInput
			if err := json.Unmarshal([]byte(req.Messages[len(req.Messages)-1].Content), &shown); err != nil {
				t.Fatal(err)
			}
			if shown.ParagraphCount != 2 {
				t.Fatalf("lost original draft size: %+v", shown)
			}
			if attempted == 1 {
				return invoke("malformed", "review_issues", `{"checks":[`), nil
			}
			want := 2
			if calls == 3 {
				want = 1
			}
			if len(shown.Claims) != want {
				t.Fatalf("calls=%d retry claims=%v", calls, shown.Indices)
			}
			var reply judgments
			for _, claim := range shown.Claims {
				reply.Checks = append(reply.Checks, judgment{Index: claim.Index, Verdict: "question", Quotes: []passageQuote{}, Facts: []string{}})
			}
			reply.Whole = wholePassed
			raw, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			return invoke("reviewed", "review_issues", string(raw)), nil
		})
		in := reviewInput{ParagraphCount: 2, Claims: []reviewClaim{{Index: 0, Text: "A", Question: true}, {Index: 1, Text: "B", Question: true}}}
		checked, run := New(m, nil, limits, nil).review(t.Context(), in, agent.Result{}, nil)
		if run.ModelCalls != calls || len(checked.Checks) != 2 || checked.Whole != wholePassed {
			t.Fatal(run, checked)
		}
	}
}
