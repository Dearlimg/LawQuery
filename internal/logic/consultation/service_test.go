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

type modelFunc func(context.Context, agent.Request) (agent.Response, error)

func (f modelFunc) Complete(ctx context.Context, req agent.Request) (agent.Response, error) {
	return f(ctx, req)
}

type corpusFixture struct {
	searches int
	query    corpus.Query
	found    []corpus.Citation
}

func (f *corpusFixture) Active(context.Context) (corpus.Snapshot, error) {
	return corpus.Snapshot{ID: "snapshot", VerifiedOn: "2026-12-09"}, nil
}

func (f *corpusFixture) Find(_ context.Context, _ corpus.Snapshot, query corpus.Query) ([]corpus.Citation, error) {
	f.searches++
	f.query = query
	if f.found != nil {
		return f.found, nil
	}
	return []corpus.Citation{{ID: "source-1", Title: "测试资料", Excerpt: "合成测试内容", DocumentType: corpus.DocumentStatute}}, nil
}

func TestSourceLookupDoesNotCallModel(t *testing.T) {
	source := &corpusFixture{}
	model := modelFunc(func(context.Context, agent.Request) (agent.Response, error) {
		t.Fatal("source lookup called the model")
		return agent.Response{}, nil
	})
	service := New(model, source, agent.DefaultLimits(), nil)
	result, code := service.Run(t.Context(), Input{
		Mode: RouteSource, StatuteName: "测试法规", Article: "第一条",
	}, nil)
	if code != status.OK || result.Status != status.SourceLookup || len(result.Citations) != 1 ||
		source.query.StatuteName != "测试法规" {
		t.Fatalf("unexpected result: %+v / %s", result, code)
	}
}

func TestAgentRejectsInventedCitationAndUsesVerifiedExcerpt(t *testing.T) {
	source := &corpusFixture{}
	var calls int
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		for _, message := range req.Messages {
			if strings.Contains(message.Content, "demo@example.com") {
				t.Fatal("sent an unredacted email to the model")
			}
		}
		switch calls {
		case 1:
			return invoke("lookup", "search_statutes", `{"query":"测试"}`), nil
		case 2:
			return invoke("duplicate", "search_statutes", `{"query":" 测试 "}`), nil
		case 3:
			return invoke("read", "get_evidence", `{"id":"source-1"}`), nil
		case 4:
			return invoke("invalid", "submit_answer", `{"issues":[{"status":"answered","text":"合成回答","citation_ids":["invented"]}]}`), nil
		case 5:
			reply := req.Messages[len(req.Messages)-1]
			if reply.ToolCallID != "invalid" || !strings.Contains(reply.Content, string(status.InvalidCitation)) {
				t.Fatalf("missing correction for the forged citation: %+v", reply)
			}
			return invoke("finish", "submit_answer", `{"issues":[{"status":"answered","text":"合成回答","citation_ids":["source-1"]}]}`), nil
		default:
			t.Fatal("unexpected extra model call")
			return agent.Response{}, nil
		}
	})
	service := New(model, source, agent.DefaultLimits(), nil)
	progress := []Progress{}
	result, code := service.RunWithProgress(
		t.Context(),
		Input{Message: "测试问题 demo@example.com"},
		nil,
		func(stage Progress) { progress = append(progress, stage) },
	)
	if !slices.Equal(progress, []Progress{ProgressSearching, ProgressChecking, ProgressDrafting}) {
		t.Fatalf("unexpected progress sequence: %v", progress)
	}
	if code != status.OK || result.Status != status.Answered || source.searches != 1 ||
		len(result.Citations) != 1 || result.Citations[0].Excerpt != "合成测试内容" {
		t.Fatalf("unexpected result: %+v / %s (searches %d)", result, code, source.searches)
	}
}

func TestAgentFallbackKeepsVerifiedSources(t *testing.T) {
	source := &corpusFixture{}
	var calls int
	model := modelFunc(func(context.Context, agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			return invoke("lookup", "search_statutes", `{"query":"测试"}`), nil
		}
		return agent.Response{}, context.DeadlineExceeded
	})
	service := New(model, source, agent.DefaultLimits(), nil)
	result, code := service.Run(t.Context(), Input{Message: "测试"}, nil)
	if code != status.OK || result.Status != status.RetrievalOnly || len(result.Citations) != 1 ||
		result.StopReason != status.ModelError {
		t.Fatalf("unexpected fallback: %+v / %s", result, code)
	}
}

func TestFollowupKeepsCurrentQuestionAndRecentAssistantContext(t *testing.T) {
	history := []Turn{
		{Message: "较早的事实", Result: Result{Route: RouteAgent, Issues: []Issue{
			{Status: status.Answered, Text: "较早的结论"},
			{Status: status.NeedsClarification, Text: "哪一天交付？"},
		}}},
		{Message: "上周交付", Result: Result{Route: RouteAgent}},
		{Message: "证据有哪些？", Result: Result{Route: RouteAgent, Issues: []Issue{
			{Status: status.Answered, Text: "1. 合同文本。\n2. 催告送达回执。联系 demo@example.com。"},
		}}},
		{Message: "查原文", Result: Result{Route: RouteSource}},
	}
	const latest = "你说的第二项怎么保存？"
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		if got := req.Messages[len(req.Messages)-1]; got.Role != agent.RoleUser || got.Content != latest {
			t.Fatalf("latest question changed: %+v", got)
		}
		var got []string
		for _, message := range req.Messages {
			if message.Role == agent.RoleAssistant {
				got = append(got, message.Content)
			}
		}
		want := []string{"哪一天交付？", "1. 合同文本。\n2. 催告送达回执。联系 [已隐去]。"}
		if !slices.Equal(got, want) {
			t.Fatalf("assistant context = %q, want %q", got, want)
		}
		return invoke("finish", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"您是通过什么渠道送达的？","citation_ids":[]}]}`), nil
	})
	service := New(model, &corpusFixture{}, agent.DefaultLimits(), nil)
	result, code := service.Run(t.Context(), Input{Message: latest}, history)
	if code != status.OK || result.StopReason != status.Completed {
		t.Fatalf("unexpected result: %+v / %s", result, code)
	}
}

func TestMemoryRecallKeepsRecentFactUnderBudgetPressure(t *testing.T) {
	const remembered = "已书面通知，联系人 [已隐去]。"
	limits := agent.DefaultLimits()
	limits.Tokens = 8192
	ctx := WithPreparedRun(t.Context(), PreparedRun{Facts: []Fact{
		{MessageID: "old", Text: strings.Repeat("旧", 3000)},
		{MessageID: "recent", Text: "已书面通知，联系人 demo@example.com。"},
	}})
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		if !slices.ContainsFunc(req.Messages, func(message agent.Message) bool {
			return message.Role == agent.RoleUser && strings.Contains(message.Content, remembered) &&
				strings.Contains(message.Content, `"message_id":"recent"`)
		}) {
			t.Fatal("recent redacted fact and provenance were lost under budget pressure")
		}
		return invoke("answer", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"请补充日期。","citation_ids":[]}]}`), nil
	})
	result, _ := New(model, &corpusFixture{}, limits, nil).Run(ctx, Input{Message: "下一步该怎么办？"}, nil)
	if result.StopReason != status.Completed {
		t.Fatalf("unexpected result: %s", result.StopReason)
	}
}

func invoke(id, name, arguments string) agent.Response {
	return agent.Response{
		Message: agent.Message{
			Role: agent.RoleAssistant,
			ToolCalls: []agent.Call{{ID: id, Type: agent.FunctionType,
				Function: agent.Function{Name: name, Arguments: arguments}}},
		},
		TotalTokens: 64,
	}
}
