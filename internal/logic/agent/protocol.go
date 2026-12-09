package agent

import (
	"context"
	"encoding/json"
	"time"
)

type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Tool struct {
	Definition Definition
	Run        func(context.Context, json.RawMessage) (json.RawMessage, error)
	Terminal   bool
}

type Function struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type Call struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function Function `json:"function"`
}

type Message struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCalls  []Call `json:"tool_calls,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

type Request struct {
	Messages  []Message
	Tools     []Definition
	MaxOutput int
}

type Response struct {
	Message      Message
	TotalTokens  int
	FinishReason string
}

type Model interface {
	Complete(context.Context, Request) (Response, error)
}

type Limits struct {
	Timeout    time.Duration
	ModelCalls int
	ToolCalls  int
	Tokens     int
	MaxOutput  int
}

func DefaultLimits() Limits {
	return Limits{
		Timeout: 18 * time.Second, ModelCalls: 5, ToolCalls: 8, Tokens: 32000, MaxOutput: 1024,
	}
}

type Result struct {
	StopReason string
	Answer     json.RawMessage
	ModelCalls int
	ToolCalls  int
	Tokens     int
}

type Event struct {
	Kind     string
	CallID   string
	Tool     string
	Code     string
	Duration time.Duration
	Tokens   int
}
