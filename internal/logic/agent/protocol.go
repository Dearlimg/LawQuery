package agent

import (
	"context"
	"encoding/json"
	"time"

	"LawQuery/internal/status"
)

const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
	FunctionType  = "function"
	FinishTools   = "tool_calls"

	defaultTimeout    = 45 * time.Second
	defaultModelCalls = 10
	defaultToolCalls  = 20
	defaultTokens     = 64000
	defaultMaxOutput  = 1536
)

type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// ToolCheck lets a tool consult an isolated verifier. Its usage is charged to
// the calling turn. A nonempty Feedback keeps the original tool exchange open.
type ToolCheck struct {
	Usage    Result
	Feedback json.RawMessage
	Stop     status.Code
}

type Tool struct {
	Check      func(context.Context, json.RawMessage, Result) ToolCheck
	Definition Definition
	Run        func(context.Context, json.RawMessage) (json.RawMessage, error)
	Terminal   bool
	// Replayable results may be compacted after a newer tool batch has been delivered.
	Replayable bool
	// Compact summarizes previously delivered results under context pressure.
	Compact func(json.RawMessage) string
	// OnSuccess records a validated payload only when it fits the next request.
	OnSuccess func(json.RawMessage)
}

// Rejection carries a safe error code that can be sent back to the model.
type Rejection struct {
	Code status.Code
	// Hint is a trusted correction for the model. Never include raw arguments or provider errors.
	Hint string
}

func (r Rejection) Error() string { return string(r.Code) }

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

// Reserve holds back capacity for tool-side work. It is recomputed after
// each exchange, so a verified candidate can use the last call to finish.
type Reserve struct {
	ModelCalls int
	ToolCalls  int
	Tokens     int
}

// Turn separates optional history from the messages required for the current question.
type Turn struct {
	Reserve  func() Reserve
	System   []Message
	History  [][]Message
	Context  []Message
	Question Message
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
		Timeout: defaultTimeout, ModelCalls: defaultModelCalls, ToolCalls: defaultToolCalls,
		Tokens: defaultTokens, MaxOutput: defaultMaxOutput,
	}
}

type Result struct {
	StopReason status.Code
	Answer     json.RawMessage
	ModelCalls int
	ToolCalls  int
	Tokens     int
}

type Event struct {
	ProviderStatus int
	ValidationRule string
	Kind           string
	CallID         string
	Tool           string
	Code           status.Code
	Duration       time.Duration
	Tokens         int
}
