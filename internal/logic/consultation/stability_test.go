package consultation

import (
	"context"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestFeedbackStaysWithLatestQuestionAfterRetrievalOnly(t *testing.T) {
	const injury = "如果讨薪被老板打了，怎么办"
	history := []Turn{{Message: wageJourney[0], Result: Result{
		Route: RouteAgent, Issues: []Issue{{Status: status.Answered, Text: "上一轮待复核内容"}},
	}}}
	for _, step := range []struct{ message, question, hint string }{
		{"你的回答可信不", wageJourney[0], "上一轮待复核内容"},
		{"我要的是建议", injury, injury},
		{"那我接下来该怎么做", injury, injury},
	} {
		model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
			if req.Messages[len(req.Messages)-1].Content != step.message {
				t.Fatal("lost question", step)
			}
			found := false
			for _, m := range req.Messages {
				if strings.Contains(m.Content, step.hint) {
					found = true
				}
			}
			if !found {
				t.Fatal("lost feedback", step)
			}
			return agent.Response{}, context.DeadlineExceeded
		})
		r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).Run(t.Context(), Input{Message: step.message}, history)
		if step.question == injury && r.SafetyNotice == "" {
			t.Fatal("lost injury context")
		}
		history = append(history, Turn{Message: step.message, Result: Result{Route: RouteAgent}})
		if step.question != injury {
			history = append(history, Turn{Message: injury, Result: Result{Route: RouteAgent, Status: status.RetrievalOnly}})
		}
	}
	for _, q := range []string{"你的回答可信不，房东不退押金怎么办", "我要的是建议，律师费多少"} {
		if modelTurn(q, history, nil, nil).Question.Content != q {
			t.Fatal("overwrote new question")
		}
	}
}

func TestPartialAnswerAfterInvalidCitationAndModelBudget(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{
		{ID: "h", Topic: "injury", DocumentType: corpus.DocumentStatute, Excerpt: "伤情鉴定", SourceURL: "https://fixture.test/full"},
		{ID: "w", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: "工资"},
	}}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		last := req.Messages[len(req.Messages)-1].Content
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"讨薪被打了"}`), nil
		case 2:
			return invoke("g", getEvidence, `{"ids":["h","w"]}`), nil
		case 3:
			if strings.Contains(last, "fixture.test") || !strings.Contains(last, "injury") {
				t.Fatal(last)
			}
			return invoke("bad", submitAnswer, `{"issues":[
              {"topic":"labor","status":"answered","text":"不要展示错误内容","citation_ids":["missing"]},
              {"topic":"injury","status":"answered","text":"伤情鉴定","citation_ids":["h"]}
            ]}`), nil
		case 4:
			if !strings.Contains(last, "injury/h") || !strings.Contains(last, "labor/w") {
				t.Fatal(last)
			}
			return invoke("reread", getEvidence, `{"id":"w"}`), nil
		default:
			return invoke("late", getEvidence, `{"id":"w"}`), nil
		}
	})
	q := Input{Message: "如果讨薪被老板打了，怎么办"}
	r, code := New(model, source, agent.DefaultLimits(), nil).Run(t.Context(), q, nil)
	if code != status.OK || r.StopReason != status.ModelBudget || r.Status != status.Answered {
		t.Fatal(r)
	}
	if len(r.Issues) != 2 || r.Issues[1].Topic != "injury" || r.Issues[0].Status != status.InsufficientEvidence {
		t.Fatal(r)
	}
	if len(r.Citations) != 1 || r.Citations[0].SourceURL == "" || strings.Contains(r.Issues[0].Text, "错误内容") {
		t.Fatal(r)
	}
}

func TestEarlyAbstentionRetriesSearch(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("early", submitAnswer, `{"issues":[{"status":"insufficient_evidence","text":"","citation_ids":[]}]}`), nil
		case 2:
			return invoke("s", searchStatutes, `{"query":"公司拖欠工资"}`), nil
		case 3:
			return invoke("read", getEvidence, `{"id":"source-1"}`), nil
		default:
			return invoke("done", submitAnswer, `{"issues":[
            {"status":"answered","text":"合成测试内容","citation_ids":["source-1"]},
            {"status":"insufficient_evidence","text":"","gap":"other_costs","citation_ids":[]},
            {"status":"insufficient_evidence","text":"","gap":"legal_aid","citation_ids":[]}
        ]}`), nil
		}
	})
	r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).Run(t.Context(), Input{Message: wageJourney[0]}, nil)
	if calls != 4 || r.Status != status.Answered || len(r.Issues) != 3 {
		t.Fatal(calls, r)
	}
}

func TestBudgetForReviewWithThreeSearches(t *testing.T) {
	// Replay the model usage pattern with synthetic passages and long source URLs.
	source := &corpusFixture{}
	for _, id := range "abcdefghij" {
		source.found = append(source.found, corpus.Citation{
			ID: string(id), Title: "合成劳动资料", DocumentType: corpus.DocumentStatute, Topic: "labor",
			Excerpt: strings.Repeat("合成原文", 50), SourceURL: "https://fixture.test/" + strings.Repeat("x", 600),
		})
	}
	steps := []agent.Response{
		invoke("s1", searchStatutes, `{"query":"欠薪"}`),
		invoke("g1", getEvidence, `{"ids":["a","b","c","d","e"]}`),
		invoke("s2", searchStatutes, `{"query":"劳动仲裁"}`),
		invoke("g2", getEvidence, `{"ids":["f","g","h","i","j"]}`),
		invoke("done", submitAnswer, `{"issues":[{"status":"answered","text":"合成原文","citation_ids":["a"]}]}`),
	}
	extra := invoke("s3", searchStatutes, `{"query":"解除劳动合同"}`)
	steps[2].Message.ToolCalls = append(steps[2].Message.ToolCalls, extra.Message.ToolCalls...)
	used := []int{2183, 2901, 4257, 4698, 3500}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		response := steps[calls]
		response.TotalTokens = used[calls]
		calls++
		if calls == len(steps) {
			t.Log("terminal reservation", agent.EstimateRequest(req))
		}
		return response, nil
	})
	history := []Turn{{Message: wageJourney[0], Result: Result{Route: RouteAgent, Issues: []Issue{
		{Status: status.Answered, Text: strings.Repeat("待核对内容", 100)},
	}}}}
	r, _ := New(model, source, agent.DefaultLimits(), nil).Run(t.Context(), Input{Message: "你的回答可信不"}, history)
	if r.Status != status.Answered || source.searches != 3 {
		t.Fatal(r.StopReason, calls, source.searches)
	}
}

func TestBudgetWithoutSearchDoesNotClaimMissingLaw(t *testing.T) {
	limits := agent.DefaultLimits()
	limits.Tokens = limits.MaxOutput + 1
	model := modelFunc(func(context.Context, agent.Request) (agent.Response, error) {
		t.Fatal("unexpected model request")
		return agent.Response{}, nil
	})
	r, _ := New(model, &corpusFixture{}, limits, nil).Run(t.Context(), Input{Message: wageJourney[0]}, nil)
	if r.Status != status.ServiceUnavailable || r.StopReason != status.TokenBudget {
		t.Fatal(r)
	}
}
