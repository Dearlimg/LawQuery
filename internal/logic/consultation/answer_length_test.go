package consultation

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

type lengthFixture struct{ corpusFixture }

func (lengthFixture) Find(_ context.Context, _ corpus.Snapshot, q corpus.Query) ([]corpus.Citation, error) {
	if q.Article == "1" || q.Article == "8" {
		return []corpus.Citation{}, nil
	}
	return []corpus.Citation{{
		ID: q.Article, Article: q.Article, DocumentType: corpus.DocumentStatute, Excerpt: "合成测试内容",
	}}, nil
}

func lookupBatch(articles ...int) agent.Response {
	resp := agent.Response{Message: agent.Message{Role: agent.RoleAssistant, ToolCalls: []agent.Call{}}}
	for _, article := range articles {
		id := strconv.Itoa(article)
		call := invoke("lookup"+id, lookupStatute, `{"name":"示例法","article":"`+id+`"}`)
		resp.Message.ToolCalls = append(resp.Message.ToolCalls, call.Message.ToolCalls...)
	}
	return resp
}

// Reproduce alternating text/maxLength failures and valid submissions sent
// back by the verifier. The third long draft must still be repairable.
func TestLongDraftBetweenReviews(t *testing.T) {
	const draft = `{"issues":[{"issue_id":"p1","status":"answered","text":"TEXT","citation_ids":["2","3","4","5","6","7"]}]}`
	long := strings.Replace(draft, "TEXT", strings.Repeat("字", maxIssueRunes)+"长", 1)
	const rejected = `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`
	const final = `{"issues":[
		{"issue_id":"p1","status":"answered","text":"合成测试内容。","citation_ids":["2"]},
		{"issue_id":"p2","status":"guidance","text":"建议保留记录。","citation_ids":[]}]}`
	responses := []agent.Response{
		lookupBatch(1, 2, 3), lookupBatch(4, 5, 6), lookupBatch(7, 8),
		invoke("long1", submitAnswer, long),
		invoke("short1", submitAnswer, strings.Replace(draft, "TEXT", "推断一", 1)),
		invoke("reject1", "review_issues", rejected),
		invoke("retry1", "review_issues", rejected),
		invoke("read1", getEvidence, `{"ids":["2","3","4"]}`),
		invoke("read2", getEvidence, `{"ids":["5","6","7"]}`),
		invoke("long2", submitAnswer, long),
		invoke("short2", submitAnswer, strings.Replace(draft, "TEXT", "推断二", 1)),
		invoke("reject2", "review_issues", rejected),
		invoke("retry2", "review_issues", rejected),
		invoke("long3", submitAnswer, long),
		invoke("final", submitAnswer, final),
		invoke("ok", "review_issues", `{"checks":[
			{"index":0,"verdict":"rule","quotes":[{"id":"2","quote":"合成测试"}],"facts":[]},
			{"index":1,"verdict":"question","quotes":[],"facts":[]}]}`),
	}
	// Measured aggregate usage for the first fourteen calls, including verifier retries.
	for i, n := range []int{3651, 4074, 4651, 5328, 5910, 2602, 2428, 5644, 5844, 6741, 7295, 2548, 2408, 7856} {
		responses[i].TotalTokens = n
	}
	model := streamModelFunc(func(_ context.Context, req agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
		if len(responses) == 0 {
			t.Fatal("unexpected model call")
		}
		next := responses[0]
		responses = responses[1:]
		call := next.Message.ToolCalls[0]
		last := req.Messages[len(req.Messages)-1]
		if strings.HasPrefix(last.ToolCallID, "long") {
			if !strings.Contains(last.Content, "拆分") || !strings.Contains(last.Content, "600") {
				t.Errorf("missing length correction: %s", last.Content)
			}
		}
		if call.ID == "long3" {
			history := exchangeText(req)
			if includes(history, "推断一", "long1", "long2") || !strings.Contains(history, "推断二") {
				t.Error("expected only the latest reviewed draft")
			}
			if last.ToolCallID != "short2" || !strings.Contains(history, "合成测试内容") {
				t.Error("lost latest findings or evidence")
			}
			if !strings.Contains(last.Content, "拆分") {
				t.Error("missing guidance on revising an unverified multi-source paragraph")
			}
		}
		emit(agent.Chunk{ToolCallID: call.ID, ToolName: call.Function.Name, ArgumentsDelta: call.Function.Arguments})
		return next, nil
	})
	var visible string
	stream := NewEmitter("test", func(_ int64, p Part) {
		switch p.Type {
		case PartTextDelta:
			visible += p.Delta
		case PartTextReset:
			if strings.Contains(visible, "长") {
				t.Error("preview leaked text beyond the limit")
			}
			visible = ""
		}
	})
	limits := agent.Limits{Timeout: 45 * time.Second, ModelCalls: 20, ToolCalls: 32, Tokens: 128000, MaxOutput: 2048}
	svc := New(model, &lengthFixture{}, limits, nil).WithApplicabilityReview()
	r, code := svc.RunWithEvents(t.Context(), Input{Message: "公司拖欠工资，我可以怎么处理？"}, nil, stream)
	if code != status.OK || r.StopReason != status.Completed || len(responses) != 0 {
		t.Fatal(code, r.StopReason, len(responses))
	}
	if visible != "合成测试内容。建议保留记录。" || len(r.Citations) != 1 {
		t.Fatal(visible, r.Citations)
	}
	var failures int
	for _, step := range r.Process.Steps {
		if step.State == StateFailed && strings.Contains(step.Summary, "600") {
			failures++
		}
	}
	if failures != 3 {
		t.Fatal("missing length diagnostics", failures)
	}
}

func TestReviewerRepairIsLocalToClaim(t *testing.T) {
	input := reviewInput{
		Question: "合成情况",
		Claims:   []reviewClaim{{Index: 0, IDs: []string{"a"}}, {Index: 1, IDs: []string{"a"}}},
		Statutes: map[string]candidate{"a": {Excerpt: "合成原文"}},
	}
	var calls int
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			return invoke("review", "review_issues", `{"checks":[
				{"index":0,"verdict":"applied","quotes":[{"id":"a","quote":"合成原文"}],"facts":[]},
				{"index":1,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		}
		var batch struct{ Claims []json.RawMessage }
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &batch); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(batch.Claims[0]), "missing_facts") ||
			!strings.Contains(string(batch.Claims[1]), "invalid_verdict") {
			t.Error("missing per-claim validation feedback")
		}
		return invoke("repair", "review_issues", `{"checks":[
			{"index":0,"verdict":"applied","quotes":[{"id":"a","quote":"合成原文"}],"facts":["合成情况"]},
			{"index":1,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
	})
	checked, usage := New(model, nil, agent.DefaultLimits(), nil).review(t.Context(), input, agent.Result{}, nil)
	if usage.ModelCalls != 2 || len(checked.Checks) != 2 || checked.Checks[1].Verdict != "mixed" {
		t.Fatal(usage, checked)
	}
}

func TestAnswerLengthBoundary(t *testing.T) {
	for _, size := range []int{maxIssueRunes, maxIssueRunes + 1} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			text := strings.Repeat("问", size-1) + "𠮷"
			args := `{"issues":[{"status":"needs_clarification","text":"` + text + `","citation_ids":[]}]}`
			var attempts int
			model := streamModelFunc(func(_ context.Context, req agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
				if req.Tools[0].Name == "review_issues" {
					return invoke("review", "review_issues", `{"checks":[
						{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
				}
				attempts++
				id := strconv.Itoa(attempts)
				before, after, _ := strings.Cut(args, "𠮷")
				emit(agent.Chunk{ToolCallID: id, ToolName: submitAnswer, ArgumentsDelta: before})
				emit(agent.Chunk{ArgumentsDelta: "𠮷" + after})
				return invoke(id, submitAnswer, args), nil
			})
			var preview string
			stream := NewEmitter("length", func(_ int64, p Part) {
				if p.Type == PartTextDelta {
					preview += p.Delta
				}
				if p.Type == PartTextReset {
					if size == maxIssueRunes || strings.Contains(preview, "𠮷") {
						t.Error("preview does not match schema limit")
					}
					preview = ""
				}
			})
			svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview()
			r, _ := svc.RunWithEvents(t.Context(), Input{Message: "测试"}, nil, stream)
			if size == maxIssueRunes {
				if r.StopReason != status.Completed || preview != text {
					t.Fatal(r.StopReason)
				}
				return
			}
			if r.StopReason != status.ToolCorrectionLimit || attempts != maxCorrections+1 {
				t.Fatal(r.StopReason, attempts)
			}
		})
	}
}
