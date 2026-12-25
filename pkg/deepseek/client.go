package deepseek

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"LawQuery/internal/logic/agent"
)

const maxResponseBytes = 1 << 20

type Client struct {
	endpoint   string
	key        string
	model      string
	http       *http.Client
	streamHTTP *http.Client
}

func New(endpoint, key, model string, timeout time.Duration) *Client {
	checkRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{
		endpoint: endpoint, key: key, model: model,
		http: &http.Client{Timeout: timeout, CheckRedirect: checkRedirect},
		// 流式请求的超时由调用方 ctx 的 deadline 约束（agent.Limits.Timeout）。
		// 这里不设 Timeout，否则长输出会在流中途被掐断。
		streamHTTP: &http.Client{CheckRedirect: checkRedirect},
	}
}

type tool struct {
	Type     string           `json:"type"`
	Function agent.Definition `json:"function"`
}

type chatRequest struct {
	Model       string            `json:"model"`
	Messages    []agent.Message   `json:"messages"`
	Tools       []tool            `json:"tools,omitempty"`
	ToolChoice  string            `json:"tool_choice,omitempty"`
	Temperature *float64          `json:"temperature,omitempty"`
	MaxTokens   int               `json:"max_tokens"`
	Thinking    map[string]string `json:"thinking"`
}

func (c *Client) chatRequest(request agent.Request) chatRequest {
	tools := make([]tool, 0, len(request.Tools))
	for _, definition := range request.Tools {
		tools = append(tools, tool{Type: agent.FunctionType, Function: definition})
	}
	payload := chatRequest{
		Model: c.model, Messages: request.Messages, Tools: tools, MaxTokens: request.MaxOutput,
		Thinking: map[string]string{"type": "disabled"},
	}
	if len(tools) > 0 {
		// Use the same low-variance sampling for streamed drafts and checks.
		payload.Temperature = new(0.0)
		payload.ToolChoice = "required"
	}
	return payload
}

func (c *Client) Complete(ctx context.Context, request agent.Request) (agent.Response, error) {
	body, err := json.Marshal(c.chatRequest(request))
	if err != nil {
		return agent.Response{}, errors.New("encode model request")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return agent.Response{}, errors.New("create model request")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(req)
	if err != nil {
		return agent.Response{}, errors.New("model request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return agent.Response{}, fmt.Errorf("model returned HTTP %d", response.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return agent.Response{}, errors.New("read model response")
	}
	var result struct {
		Choices []struct {
			Message      agent.Message `json:"message"`
			FinishReason string        `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &result); err != nil || len(result.Choices) != 1 ||
		result.Choices[0].Message.Role != agent.RoleAssistant {
		return agent.Response{}, errors.New("malformed model response")
	}
	choice := result.Choices[0]
	return agent.Response{
		Message: choice.Message, TotalTokens: result.Usage.TotalTokens, FinishReason: choice.FinishReason,
	}, nil
}
