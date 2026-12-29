package agent

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"LawQuery/internal/status"
)

type modelFunc func(context.Context, Request) (Response, error)

func (f modelFunc) Complete(ctx context.Context, req Request) (Response, error) {
	return f(ctx, req)
}

func TestPairsToolResultsAndAcceptsFinalCall(t *testing.T) {
	var requests []Request
	model := modelFunc(func(_ context.Context, request Request) (Response, error) {
		requests = append(requests, request)
		switch len(requests) {
		case 1:
			return toolResponse(
				call("one", "fixture", "{}"),
				call("two", "fixture", "[]"),
			), nil
		case 2:
			return toolResponse(call("three", "fixture", "{}"), call("four", "submit_answer", "{}")), nil
		default:
			return toolResponse(call("five", "submit_answer", "{}")), nil
		}
	})
	toolRuns := 0
	handler := func(context.Context, json.RawMessage) (json.RawMessage, error) {
		toolRuns++
		return json.RawMessage(`{"status":"ok"}`), nil
	}
	schema := json.RawMessage(`{"type":"object","additionalProperties":false}`)
	runner, err := New(model, []Tool{
		{Definition: Definition{Name: "fixture", Parameters: schema}, Run: handler},
		{Definition: Definition{Name: "submit_answer", Parameters: schema}, Run: handler, Terminal: true},
	}, Limits{Timeout: time.Second, ModelCalls: 3, ToolCalls: 5, Tokens: 4000, MaxOutput: 32})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	result := runner.Run(t.Context(), Message{Role: "user", Content: "fixture"}, nil, func(event Event) {
		kinds = append(kinds, event.Kind)
	})
	if result.StopReason != "completed" || result.ToolCalls != 5 || result.ModelCalls != 3 || toolRuns != 2 {
		t.Fatalf("unexpected result: %+v / %d handler calls", result, toolRuns)
	}
	if kinds[0] != "start" || kinds[len(kinds)-1] != "finish" {
		t.Fatalf("missing run boundary events: %v", kinds)
	}
	messages := requests[2].Messages
	got := []string{messages[2].ToolCallID, messages[3].ToolCallID, messages[5].ToolCallID, messages[6].ToolCallID}
	if !reflect.DeepEqual(got, []string{"one", "two", "three", "four"}) {
		t.Fatalf("mismatched tool IDs: %v", got)
	}
	if messages[2].Content != `{"status":"ok"}` ||
		messages[3].Content != `{"error":"invalid_arguments"}` ||
		messages[5].Content != `{"error":"terminal_must_be_alone"}` ||
		messages[6].Content != `{"error":"terminal_must_be_alone"}` {
		t.Fatalf("incorrect error results: %v", messages)
	}
}

func TestLastOpportunityOnlyOffersTerminalTools(t *testing.T) {
	for _, limits := range []Limits{
		{Timeout: time.Second, ModelCalls: 2, ToolCalls: 5, Tokens: 4000, MaxOutput: 32},
		{Timeout: time.Second, ModelCalls: 5, ToolCalls: 2, Tokens: 4000, MaxOutput: 32},
	} {
		var calls int
		model := modelFunc(func(_ context.Context, req Request) (Response, error) {
			calls++
			if calls == 1 {
				return toolResponse(call("lookup", "search", "{}")), nil
			}
			if len(req.Tools) != 1 || req.Tools[0].Name != "submit" {
				t.Fatalf("unexpected final tools: %+v", req.Tools)
			}
			return toolResponse(call("answer", "submit", "{}")), nil
		})
		run := func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage("{}"), nil
		}
		schema := json.RawMessage(`{"type":"object"}`)
		runner, err := New(model, []Tool{
			{Definition: Definition{Name: "search", Parameters: schema}, Run: run},
			{Definition: Definition{Name: "submit", Parameters: schema}, Run: run, Terminal: true},
		}, limits)
		if err != nil {
			t.Fatal(err)
		}
		got := runner.Run(t.Context(), Message{Role: RoleUser, Content: "fixture"}, nil, nil)
		if got.StopReason != status.Completed || calls != 2 {
			t.Fatalf("final submission failed: %+v", got)
		}
	}
}

func TestActualUsageBeyondBudgetStopsBeforeTool(t *testing.T) {
	model := modelFunc(func(context.Context, Request) (Response, error) {
		response := toolResponse(call("one", "submit_answer", "{}"))
		response.TotalTokens = 1025
		return response, nil
	})
	runner, err := New(model, []Tool{{
		Definition: Definition{Name: "submit_answer", Parameters: json.RawMessage(`{"type":"object"}`)},
		Terminal:   true,
		Run: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			t.Fatal("ran a tool after budget was exceeded")
			return nil, nil
		},
	}}, Limits{Timeout: time.Second, ModelCalls: 1, ToolCalls: 1, Tokens: 1024, MaxOutput: 32})
	if err != nil {
		t.Fatal(err)
	}
	result := runner.Run(t.Context(), Message{Role: "user", Content: "fixture"}, nil, nil)
	if result.StopReason != "token_budget" || result.Tokens != 1025 {
		t.Fatalf("unexpected actual usage and stop reason: %+v", result)
	}
}

func TestRunStopsOnDeadlineOrBudget(t *testing.T) {
	for _, test := range []struct {
		name   string
		tokens int
		stop   status.Code
	}{
		{"budget", 1, "token_budget"},
		{"timeout", 512, "timeout"},
	} {
		t.Run(test.name, func(t *testing.T) {
			modelCalls := 0
			model := modelFunc(func(ctx context.Context, _ Request) (Response, error) {
				modelCalls++
				<-ctx.Done()
				return Response{}, ctx.Err()
			})
			runner, err := New(model, nil, Limits{
				Timeout: 25 * time.Millisecond, ModelCalls: 1, ToolCalls: 1, Tokens: test.tokens, MaxOutput: 1,
			})
			if err != nil {
				t.Fatal(err)
			}
			result := runner.Run(t.Context(), Message{Role: "user", Content: "fixture"}, nil, nil)
			if result.StopReason != test.stop || (test.name == "budget" && modelCalls != 0) {
				t.Fatalf("unexpected result: %+v", result)
			}
		})
	}
}

func TestTrimsWholeHistoryTurns(t *testing.T) {
	model := modelFunc(func(_ context.Context, request Request) (Response, error) {
		if len(request.Messages) != 2 || request.Messages[0].Role != "system" || request.Messages[1].Content != "current" {
			t.Fatalf("unexpected trimmed history: %+v", request.Messages)
		}
		return Response{}, nil
	})
	runner, err := New(model, nil, Limits{
		Timeout: time.Second, ModelCalls: 1, ToolCalls: 1, Tokens: 400, MaxOutput: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	runner.Run(t.Context(), Message{Role: "user", Content: "current"}, [][]Message{{
		{Role: "system", Content: "system"},
	}, {
		{Role: "user", Content: string(make([]byte, 1000))},
		{Role: "assistant", Content: "answer"},
	}}, nil)
}

func call(id, name, args string) Call {
	return Call{ID: id, Type: "function", Function: Function{Name: name, Arguments: args}}
}

func toolResponse(calls ...Call) Response {
	return Response{Message: Message{Role: "assistant", ToolCalls: calls}}
}

type failingStreamModel struct {
	stream    func() error
	completes int
}

func (m *failingStreamModel) Stream(context.Context, Request, func(Chunk)) (Response, error) {
	return Response{}, m.stream()
}

func (m *failingStreamModel) Complete(context.Context, Request) (Response, error) {
	m.completes++
	return Response{}, status.ErrQuotaExhausted
}

func TestStreamFallbackHonorsCancellationAndQuota(t *testing.T) {
	for _, tc := range []struct {
		name     string
		want     status.Code
		fallback int
	}{
		{name: "provider failure", want: status.QuotaExhausted, fallback: 1},
		{name: "quota refusal", want: status.QuotaExhausted},
		{name: "accounting failure", want: status.ModelError},
		{name: "forbidden", want: status.ModelError},
		{name: "rate limited", want: status.ModelError},
		{name: "cancellation", want: status.UserCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			model := &failingStreamModel{stream: func() error {
				switch tc.name {
				case "cancellation":
					cancel()
					return ctx.Err()
				case "quota refusal":
					return status.ErrQuotaExhausted
				case "forbidden":
					return ModelHTTPError(403)
				case "rate limited":
					return ModelHTTPError(429)
				case "accounting failure":
					return ErrModelAccounting
				default:
					return errors.New("stream unavailable")
				}
			}}
			runner, err := New(model, nil, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			got := runner.RunStream(ctx, Message{Role: RoleUser, Content: "example"}, nil, nil, func(Chunk) {})
			if got.StopReason != tc.want || model.completes != tc.fallback {
				t.Fatalf("stop reason %q, fallback calls %d", got.StopReason, model.completes)
			}
			if got.ModelCalls != 1+tc.fallback {
				t.Fatalf("model calls = %d, want %d", got.ModelCalls, 1+tc.fallback)
			}
		})
	}
}

func TestStreamFallbackRequiresAnotherModelCall(t *testing.T) {
	model := &failingStreamModel{stream: func() error { return errors.New("stream unavailable") }}
	limits := DefaultLimits()
	limits.ModelCalls = 1
	runner, err := New(model, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	got := runner.RunStream(t.Context(), Message{Role: RoleUser, Content: "example"}, nil, nil, func(Chunk) {})
	if got.StopReason != status.ModelBudget || model.completes != 0 || got.ModelCalls != 1 {
		t.Fatalf("unexpected fallback with no calls left: %+v, complete=%d", got, model.completes)
	}
}

func TestStreamFallbackReservesAnotherTokenBudget(t *testing.T) {
	model := &failingStreamModel{stream: func() error { return errors.New("stream unavailable") }}
	limits := DefaultLimits()
	question := Message{Role: RoleUser, Content: "example"}
	reservation := EstimateRequest(Request{Messages: []Message{question}, Tools: []Definition{}, MaxOutput: limits.MaxOutput})
	limits.Tokens = 2*reservation - 1
	runner, err := New(model, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	got := runner.RunStream(t.Context(), question, nil, nil, func(Chunk) {})
	if got.StopReason != status.TokenBudget || model.completes != 0 || got.Tokens != reservation {
		t.Fatalf("fallback exceeded token budget: %+v, complete=%d", got, model.completes)
	}
}

func TestFinishBeforeNextToolWouldConsumeSubmissionBudget(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req Request) (Response, error) {
		calls++
		if calls == 1 {
			r := toolResponse(call("read", "read", "{}"))
			r.TotalTokens = 400
			return r, nil
		}
		if len(req.Tools) != 1 || req.Tools[0].Name != "submit" {
			t.Fatalf("offered another read without room to submit (cost %d)", EstimateRequest(req))
		}
		resp := toolResponse(call("done", "submit", "{}"))
		resp.TotalTokens = 300
		return resp, nil
	})
	run := func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"text":"fixture"}`), nil
	}
	schema := json.RawMessage(`{"type":"object"}`)
	runner, err := New(model, []Tool{
		{Definition: Definition{Name: "read", Parameters: schema}, Run: run},
		{Definition: Definition{Name: "submit", Parameters: schema}, Run: run, Terminal: true},
	}, Limits{Timeout: time.Second, ModelCalls: 6, ToolCalls: 8, Tokens: 1100, MaxOutput: 100})
	if err != nil {
		t.Fatal(err)
	}
	got := runner.Run(t.Context(), Message{Role: RoleUser, Content: "question"}, nil, nil)
	if got.StopReason != status.Completed || got.Tokens != 700 {
		t.Fatal(got)
	}
}

func TestBatchLargerThanToolLimitStillPairsSkippedCalls(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req Request) (Response, error) {
		calls++
		if calls == 1 {
			return toolResponse(call("one", "read", "{}"), call("two", "read", "{}"), call("three", "read", "{}")), nil
		}
		messages := req.Messages
		if len(messages) != 5 || messages[3].ToolCallID != "two" || messages[4].ToolCallID != "three" || messages[3].Content != `{"error":"tool_budget"}` || messages[4].Content != messages[3].Content {
			t.Fatal(messages)
		}
		return toolResponse(call("done", "submit", "{}")), nil
	})
	run := func(context.Context, json.RawMessage) (json.RawMessage, error) { return json.RawMessage("{}"), nil }
	schema := json.RawMessage(`{"type":"object"}`)
	runner, err := New(model, []Tool{
		{Definition: Definition{Name: "read", Parameters: schema}, Run: run},
		{Definition: Definition{Name: "submit", Parameters: schema}, Run: run, Terminal: true},
	}, Limits{Timeout: time.Second, ModelCalls: 6, ToolCalls: 2, Tokens: 4000, MaxOutput: 100})
	if err != nil {
		t.Fatal(err)
	}
	got := runner.Run(t.Context(), Message{Role: RoleUser, Content: "question"}, nil, nil)
	if got.StopReason != status.Completed || got.ToolCalls != 2 {
		t.Fatal(got)
	}
}

func TestTerminalSchemaRejectionReportsOnlyRule(t *testing.T) {
	limits := DefaultLimits()
	limits.ModelCalls = 1
	model := modelFunc(func(context.Context, Request) (Response, error) {
		return toolResponse(call("c", "review_issues", `{"verdict":"sensitive-value"}`)), nil
	})
	runner, err := New(model, []Tool{{
		Definition: Definition{Name: "review_issues", Parameters: json.RawMessage(`{"type":"object","properties":{"verdict":{"enum":["rule"]}}}`)},
		Terminal:   true, Run: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			t.Fatal("invalid executed")
			return nil, nil
		},
	}}, limits)
	if err != nil {
		t.Fatal(err)
	}
	var rule string
	r := runner.RunTurn(t.Context(), Turn{Question: Message{Role: RoleUser, Content: "fixture"}}, func(e Event) {
		if e.Kind == EventTool {
			rule = e.ValidationRule
		}
	}, nil)
	if r.StopReason != status.TerminalRejected || rule != "/properties/verdict/enum" {
		t.Fatal(r.StopReason, rule)
	}
}
