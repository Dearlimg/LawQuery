package consultation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestCompleteRevisionsInSameLoop(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{{ID: "a", DocumentType: corpus.DocumentStatute, Excerpt: "可以提出申请。"}}}
	calls := 0
	const draft = `{"note":"旧笔记","issues":[{"issue_id":"a","status":"answered","text":"一定受理","citation_ids":["a"]},{"issue_id":"b","status":"needs_clarification","text":"当日办结？","citation_ids":[]}]}`
	const final = `{"note":"待确认受理地","issues":[{"issue_id":"b","status":"insufficient_evidence","text":"还无法确认当地办理时长。","citation_ids":[]},{"issue_id":"a","status":"answered","text":"可以提出申请。","citation_ids":["a"]}]}`
	m := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		last := req.Messages[len(req.Messages)-1]
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"申请"}`), nil
		case 2:
			return invoke("draft", submitAnswer, draft), nil
		case 3:
			return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"mixed","reason":"不能保证受理","quotes":[],"facts":[]},{"index":1,"verdict":"unsupported","quotes":[],"facts":[]}]}`), nil
		case 4:
			if last.ToolCallID != "draft" || !strings.Contains(last.Content, "不能保证受理") || len(req.Messages) < 6 {
				t.Errorf("lost tool feedback: %v", last)
			}
			return invoke("final", submitAnswer, final), nil
		case 5:
			return invoke("v3", "review_issues", `{"whole":"passed","checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]},{"index":1,"verdict":"rule","quotes":[{"id":"a","quote":"可以提出申请"}],"facts":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	streaming := streamModelFunc(func(ctx context.Context, req agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
		resp, err := m.Complete(ctx, req)
		call := resp.Message.ToolCalls[0]
		emit(agent.Chunk{ToolCallID: call.ID, ToolName: call.Function.Name, ArgumentsDelta: call.Function.Arguments})
		return resp, err
	})
	var visible string
	var tokens, resets int
	emit := NewEmitter("test", func(_ int64, p Part) {
		if p.Type == PartTextReset {
			visible = ""
			resets++
		}
		if p.Type == PartTextDelta {
			visible += p.Delta
		}
		if p.Type == PartFinish {
			tokens = p.Tokens
		}
	})
	r, code := New(streaming, source, agent.DefaultLimits(), nil).WithApplicabilityReview().RunWithEvents(t.Context(), Input{Message: "能申请吗？要多久？"}, nil, emit)
	if resets != 1 || visible != "还无法确认当地办理时长。可以提出申请。" {
		t.Fatal(resets, visible)
	}
	if r.Process == nil || len(r.Process.Steps) != 6 {
		t.Fatalf("missing revision history: %+v", r.Process)
	}
	steps := r.Process.Steps
	if steps[3].State != "revision" || steps[3].Summary != "2 段需要修订" {
		t.Fatal(steps[3])
	}
	if steps[5].State != StateDone || steps[5].Summary != "2 段通过复核" {
		t.Fatal(steps)
	}
	if code != status.OK || r.StopReason != status.Completed || len(r.Issues) != 2 || r.Issues[0].Text != "还无法确认当地办理时长。" || r.Issues[1].Text != "可以提出申请。" || r.note != "待确认受理地" || tokens != 5*64 {
		t.Fatal(r, tokens)
	}
}

func TestOptionalReviewOnlyApprovesExactDraft(t *testing.T) {
	for _, change := range []bool{false, true} {
		calls := 0
		m := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
			calls++
			const draft = `{"issues":[{"status":"out_of_scope","text":"你之前问过申请材料。","citation_ids":[]}]}`
			switch calls {
			case 1:
				return invoke("pre", "review_answer", draft), nil
			case 2:
				return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
			case 3:
				msg := req.Messages[len(req.Messages)-1]
				if msg.ToolCallID != "pre" || !strings.Contains(msg.Content, `"accepted":true`) {
					t.Error(msg)
				}
				if change {
					return invoke("changed", submitAnswer, strings.Replace(draft, "你之前问过申请材料。", "未经核实的法律结论", 1)), nil
				}
				return invoke("final", submitAnswer, draft), nil
			case 4:
				return invoke("deny", "review_issues", `{"checks":[{"index":0,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
			}
			t.Fatal(calls)
			return agent.Response{}, nil
		})
		limits := agent.DefaultLimits()
		limits.ModelCalls = 3
		limits.ToolCalls = 3
		if change {
			limits.ModelCalls++
			limits.ToolCalls++
		}
		r, _ := New(m, &corpusFixture{}, limits, nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "问过什么"}, nil)
		if change {
			if calls != 4 || r.StopReason == status.Completed || len(r.Issues) == 0 || strings.Contains(r.Issues[0].Text, "未经核实") {
				t.Fatal(r)
			}
		} else if calls != 3 || r.Status != status.OutOfScope || r.Issues[0].Text != "你之前问过申请材料。" {
			t.Fatal(r)
		}
	}
}

func exchangeText(req agent.Request) string {
	raw, _ := json.Marshal(req.Messages)
	return string(raw)
}

func TestRejectedClaimCannotGetAnotherVote(t *testing.T) {
	const draft = `{"issues":[{"status":"needs_clarification","text":"未经核实的断言。","citation_ids":[]}]}`
	calls := 0
	m := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("d", submitAnswer, draft), nil
		case 2:
			return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"mixed","reason":"不得夹带断言","quotes":[],"facts":[]}]}`), nil
		case 3:
			return invoke("repeat", submitAnswer, strings.Replace(draft, "needs_clarification", "out_of_scope", 1)), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	r, _ := New(m, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "怎样办理"}, nil)
	if calls != 3 || r.StopReason != status.TerminalRejected || r.Status != status.InsufficientEvidence || strings.Contains(r.Issues[0].Text, "未经核实的断言") {
		t.Fatal(r)
	}
}

func TestPartialRevisionCannotFinishAtBudgetBoundary(t *testing.T) {
	calls := 0
	m := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("d", submitAnswer, `{"note":"未通过","issues":[{"status":"needs_clarification","text":"地点在哪？","citation_ids":[]},{"status":"needs_clarification","text":"错误结论","citation_ids":[]}]}`), nil
		case 2:
			return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]},{"index":1,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
		case 3:
			return invoke("short", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"地点在哪？","citation_ids":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	limits := agent.DefaultLimits()
	limits.ToolCalls = 4
	r, _ := New(m, &corpusFixture{}, limits, nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "问两个问题"}, nil)
	if r.StopReason == status.Completed || len(r.Issues) != 2 || r.Issues[0].Text != "地点在哪？" || r.Issues[1].Status != status.InsufficientEvidence || strings.Contains(r.Issues[1].Text, "错误结论") || r.note != "" {
		t.Fatal(r)
	}
}

func TestOneRevisionPreservesCheckedAnswer(t *testing.T) {
	const first = `{"issues":[{"issue_id":"a","status":"answered","text":"可以提出申请。","citation_ids":["a"]},{"issue_id":"b","status":"guidance","text":"肯定当天办结。","citation_ids":[]}]}`
	const check = `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"可以提出申请"}],"facts":[]},{"index":1,"verdict":"mixed","quotes":[],"facts":[]}]}`
	const extra = `{"status":"guidance","text":"新增事项","citation_ids":[]}`
	for _, tc := range []struct{ name, tool, args, summary, rule string }{
		{"rejected", submitAnswer, strings.Replace(first, "当天", "明天", 1), "未通过复核", ""},
		{"excess", submitAnswer, `{"issues":[` + strings.Repeat(extra+",", 6) + extra + `]}`, "6 段", "/properties/issues/maxItems"},
		{"omission", submitAnswer, `{"issues":[{"issue_id":"a","status":"answered","text":"新草稿。","citation_ids":["a"]}]}`, "遗漏", "missing_issue_id"},
		{"preview", "review_answer", strings.Replace(first, "当天", "明天", 1), "未通过复核", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &corpusFixture{found: []corpus.Citation{{ID: "a", DocumentType: corpus.DocumentStatute, Excerpt: "可以提出申请。"}}}
			var logs strings.Builder
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				switch calls {
				case 1:
					return invoke("search", searchStatutes, `{"query":"申请"}`), nil
				case 2:
					return invoke("draft", tc.tool, first), nil
				case 3:
					return invoke("review", "review_issues", check), nil
				case 4:
					return invoke("revision", submitAnswer, tc.args), nil
				case 5:
					if req.Tools[0].Name == "review_issues" {
						return invoke("verify", "review_issues", `{"checks":[{"index":1,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
					}
				}
				t.Fatal("requested a third draft")
				return agent.Response{}, nil
			})
			svc := New(model, source, agent.DefaultLimits(), slog.New(slog.NewJSONHandler(&logs, nil))).WithApplicabilityReview()
			r, code := svc.Run(t.Context(), Input{Message: "公司拖欠工资，我可以怎么处理？"}, nil)
			if code != status.OK || r.StopReason != status.TerminalRejected || len(r.Issues) != 2 || r.Issues[0].Text != "可以提出申请。" || len(r.Citations) != 1 || r.Citations[0].ID != "a" || r.Issues[1].Status != status.InsufficientEvidence || strings.Contains(r.Issues[1].Text, "肯定") {
				t.Fatal(r)
			}
			last := r.Process.Steps[len(r.Process.Steps)-1]
			if !strings.Contains(last.Summary, tc.summary) || !strings.Contains(logs.String(), tc.rule) || strings.Contains(logs.String(), "肯定") {
				t.Fatal(last, logs.String())
			}
		})
	}
}

func TestWageFiveThenSixIssues(t *testing.T) {
	// Replay the two reviewed drafts. A third submission previously exceeded six issues.
	source := &corpusFixture{found: []corpus.Citation{{ID: "a", DocumentType: corpus.DocumentStatute, Excerpt: "合成原文依据"}}}
	draft := func(n int) string {
		var parts []string
		for i := 1; i <= n; i++ {
			text := fmt.Sprintf("已核实内容%d", i)
			if i == 4 || i == 5 {
				text = fmt.Sprintf("无依据内容%d第%d稿", i, n-4)
			}
			parts = append(parts, fmt.Sprintf(`{"issue_id":"p%d","status":"answered","text":"%s","citation_ids":["a"]}`, i, text))
		}
		return `{"issues":[` + strings.Join(parts, ",") + `]}`
	}
	const rejected = `{"index":3,"verdict":"mixed","quotes":[],"facts":[]},{"index":4,"verdict":"unsupported","quotes":[],"facts":[]}`
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"拖欠工资"}`), nil
		case 2:
			return invoke("draft", submitAnswer, draft(5)), nil
		case 3:
			return invoke("v1", "review_issues", `{"checks":[
            {"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"合成原文依据"}],"facts":[]},
            {"index":1,"verdict":"rule","quotes":[{"id":"a","quote":"合成原文依据"}],"facts":[]},
            {"index":2,"verdict":"rule","quotes":[{"id":"a","quote":"合成原文依据"}],"facts":[]},`+rejected+`]}`), nil
		case 4:
			for _, tool := range req.Tools {
				if tool.Name == "review_answer" {
					t.Fatal("preview still offered during revision")
				}
			}
			return invoke("revision", submitAnswer, draft(6)), nil
		case 5:
			return invoke("v2", "review_issues", `{"checks":[`+rejected+`,
            {"index":5,"verdict":"rule","quotes":[{"id":"a","quote":"合成原文依据"}],"facts":[]}]}`), nil
		}
		t.Fatal("unnecessary third draft")
		return agent.Response{}, nil
	})
	r, code := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "公司拖欠工资，我可以怎么处理？"}, nil)
	if code != status.OK || r.StopReason != status.TerminalRejected || len(r.Issues) != 5 || len(r.Citations) != 1 || calls != 5 {
		t.Fatal(r, calls)
	}
	for i, n := range []int{1, 2, 3, 6} {
		issue := r.Issues[i]
		if issue.Status != status.Answered || issue.Text != fmt.Sprintf("已核实内容%d", n) || len(issue.CitationIDs) != 1 {
			t.Fatal(issue)
		}
	}
	gap := r.Issues[4]
	if gap.Status != status.InsufficientEvidence || len(gap.CitationIDs) != 0 ||
		strings.Contains(gap.Text, "无依据内容") || !strings.Contains(gap.Text, "2") {
		t.Fatal(gap)
	}
}
