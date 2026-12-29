package deepseek

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"LawQuery/internal/logic/agent"
)

func TestChatCompletionToolProtocol(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-key" || r.Method != http.MethodPost {
			t.Error("unexpected request method or authorization")
		}
		var request struct {
			Thinking    struct{ Type string }
			Messages    []agent.Message
			Tools       []struct{ Type string }
			Temperature *float64
			ToolChoice  string `json:"tool_choice"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request.Temperature == nil || *request.Temperature != 0 {
			t.Error("structured tool requests must explicitly select low-variance sampling")
		}
		if request.Thinking.Type != "disabled" || len(request.Tools) != 1 || len(request.Messages) != 3 ||
			request.Messages[2].ToolCallID != "call-1" || request.ToolChoice != "required" {
			t.Errorf("unexpected request: %+v", request)
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call-2","type":"function","function":{"name":"finish","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"total_tokens":27}}`)
	}))
	defer server.Close()
	client := New(server.URL, "fixture-key", "fixture-model", time.Second)
	result, err := client.Complete(t.Context(), agent.Request{
		Messages: []agent.Message{
			{Role: "user", Content: "fixture"},
			{Role: "assistant", ToolCalls: []agent.Call{{ID: "call-1"}}},
			{Role: "tool", ToolCallID: "call-1", Content: "{}"},
		},
		Tools:     []agent.Definition{{Name: "finish", Parameters: json.RawMessage(`{"type":"object"}`)}},
		MaxOutput: 100,
	})
	if err != nil || len(result.Message.ToolCalls) != 1 || result.Message.ToolCalls[0].ID != "call-2" ||
		result.TotalTokens != 27 {
		t.Fatalf("unexpected result: %+v, error %v", result, err)
	}
}

func TestDoesNotFollowRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("redirect was followed")
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	client := New(server.URL, "fixture-key", "fixture-model", time.Second)
	if _, err := client.Complete(context.Background(), agent.Request{}); err == nil {
		t.Fatal("accepted redirect")
	}
}

func TestAccessDeniedCarriesOnlyProviderStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private upstream text", http.StatusForbidden)
	}))
	defer server.Close()
	c := New(server.URL, "secret", "test", time.Second)
	_, completeErr := c.Complete(t.Context(), agent.Request{})
	_, streamErr := c.Stream(t.Context(), agent.Request{}, nil)
	for _, err := range []error{completeErr, streamErr} {
		if err != agent.ModelHTTPError(http.StatusForbidden) || err.Error() != "model returned HTTP 403" {
			t.Fatal("expected sanitized forbidden error")
		}
	}
}
