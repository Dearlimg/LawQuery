package deepseek

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"time"

	"LawQuery/internal/logic/agent"
)

const (
	streamDoneSentinel  = "[DONE]"
	maxStreamBytes      = 8 << 20 // 单次流累计上限，防止失控输出撑爆内存
	streamRetryAttempts = 2       // 仅在「尚未收到任何 chunk」时重试
	streamRetryBase     = 250 * time.Millisecond
	streamRetryJitter   = 150 * time.Millisecond
)

// Chunk 是 agent.Chunk 的别名：既保留包内可读性，又让 *Client 直接满足
// agent.StreamingModel 能力接口（类型别名与源类型完全等价，无需转换层）。
type Chunk = agent.Chunk

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type streamRequest struct {
	Model         string            `json:"model"`
	Messages      []agent.Message   `json:"messages"`
	Tools         []tool            `json:"tools,omitempty"`
	MaxTokens     int               `json:"max_tokens"`
	Thinking      map[string]string `json:"thinking"`
	Stream        bool              `json:"stream"`
	StreamOptions streamOptions     `json:"stream_options"`
}

type streamFrame struct {
	Choices []struct {
		Delta struct {
			Content          *string `json:"content"`
			ReasoningContent *string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    *int    `json:"index"`
				ID       *string `json:"id"`
				Type     *string `json:"type"`
				Function *struct {
					Name      *string `json:"name"`
					Arguments *string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

// Stream 以 stream:true 调用模型，逐块回调 onChunk，并在流结束后返回与
// Complete 同构的 Response，供 Agent 循环继续按原语义执行工具。
//
// 超时由调用方 ctx 的 deadline 约束（agent.Limits.Timeout）；本方法不设
// http.Client.Timeout，否则长输出会在流中途被掐断。
// 重试只发生在「尚未收到任何 chunk」之前：一旦流开始，重试会导致工具重复执行。
func (c *Client) Stream(ctx context.Context, request agent.Request, onChunk func(Chunk)) (agent.Response, error) {
	if onChunk == nil {
		onChunk = func(Chunk) {}
	}
	body, err := c.streamBody(request)
	if err != nil {
		return agent.Response{}, errors.New("encode model stream request")
	}
	var lastErr error
	for attempt := 0; attempt < streamRetryAttempts; attempt++ {
		if attempt > 0 {
			wait := streamRetryBase + time.Duration(rand.N(int64(streamRetryJitter)))
			select {
			case <-ctx.Done():
				return agent.Response{}, ctx.Err()
			case <-time.After(wait):
			}
		}
		started := false
		response, err := c.doStream(ctx, body, func(chunk Chunk) {
			started = true
			onChunk(chunk)
		})
		if err == nil {
			return response, nil
		}
		lastErr = err
		if started {
			break
		}
	}
	return agent.Response{}, lastErr
}

func (c *Client) streamBody(request agent.Request) ([]byte, error) {
	tools := make([]tool, 0, len(request.Tools))
	for _, definition := range request.Tools {
		tools = append(tools, tool{Type: agent.FunctionType, Function: definition})
	}
	// Thinking 维持原有 disabled 取值，不改变现有请求契约；
	// reasoning_content 只在平台确实返回时才被消费（兼容层，不假设字段必然存在）。
	return json.Marshal(streamRequest{
		Model: c.model, Messages: request.Messages, Tools: tools, MaxTokens: request.MaxOutput,
		Thinking: map[string]string{"type": "disabled"}, Stream: true,
		StreamOptions: streamOptions{IncludeUsage: true},
	})
}

func (c *Client) doStream(ctx context.Context, body []byte, onChunk func(Chunk)) (agent.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return agent.Response{}, errors.New("create model stream request")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.streamHTTP.Do(req)
	if err != nil {
		return agent.Response{}, errors.New("model stream request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return agent.Response{}, fmt.Errorf("model stream returned HTTP %d", resp.StatusCode)
	}
	return decodeStream(ctx, resp.Body, onChunk)
}

func decodeStream(ctx context.Context, body io.Reader, onChunk func(Chunk)) (agent.Response, error) {
	reader := bufio.NewReader(body)
	acc := newStreamAccumulator()
	var total int
	seenDone := false
	for {
		if err := ctx.Err(); err != nil {
			return agent.Response{}, err
		}
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			total += len(line)
			if total > maxStreamBytes {
				return agent.Response{}, errors.New("model stream too large")
			}
			line = strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(line, "data:") {
				data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				switch {
				case data == streamDoneSentinel:
					seenDone = true
				case data == "" || strings.HasPrefix(data, ":"):
					// 空帧与注释帧（心跳）忽略
				default:
					var frame streamFrame
					if json.Unmarshal([]byte(data), &frame) != nil {
						return agent.Response{}, errors.New("malformed model stream chunk")
					}
					for _, chunk := range frame.chunks() {
						onChunk(chunk)
						acc.add(chunk)
					}
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return agent.Response{}, errors.New("read model stream")
		}
	}
	if !seenDone && acc.finishReason == "" {
		return agent.Response{}, errors.New("model stream ended before completion")
	}
	return acc.response(), nil
}

func (f streamFrame) chunks() []Chunk {
	var out []Chunk
	if f.Usage != nil {
		out = append(out, Chunk{
			ToolCallIndex: -1,
			PromptTokens:  f.Usage.PromptTokens, CompletionTokens: f.Usage.CompletionTokens,
			TotalTokens: f.Usage.TotalTokens,
		})
	}
	if len(f.Choices) == 0 {
		return out
	}
	choice := f.Choices[0]
	base := Chunk{ToolCallIndex: -1}
	if choice.Delta.Content != nil {
		base.Content = *choice.Delta.Content
	}
	if choice.Delta.ReasoningContent != nil {
		base.Reasoning = *choice.Delta.ReasoningContent
	}
	if choice.FinishReason != nil {
		base.FinishReason = *choice.FinishReason
	}
	if base.Content != "" || base.Reasoning != "" || base.FinishReason != "" {
		out = append(out, base)
	}
	for _, call := range choice.Delta.ToolCalls {
		chunk := Chunk{ToolCallIndex: -1}
		if call.Index != nil {
			chunk.ToolCallIndex = *call.Index
		}
		if call.ID != nil {
			chunk.ToolCallID = *call.ID
		}
		if call.Type != nil {
			chunk.ToolCallType = *call.Type
		}
		if call.Function != nil {
			if call.Function.Name != nil {
				chunk.ToolName = *call.Function.Name
			}
			if call.Function.Arguments != nil {
				chunk.ArgumentsDelta = *call.Function.Arguments
			}
		}
		out = append(out, chunk)
	}
	return out
}

// streamAccumulator 把分片还原成完整的 tool_calls，保持与 Complete 相同的 Response 语义。
type streamAccumulator struct {
	calls        map[int]*agent.Call
	content      strings.Builder
	finishReason string
	totalTokens  int
}

func newStreamAccumulator() *streamAccumulator {
	return &streamAccumulator{calls: make(map[int]*agent.Call)}
}

func (a *streamAccumulator) add(chunk Chunk) {
	if chunk.Content != "" {
		a.content.WriteString(chunk.Content)
	}
	if chunk.FinishReason != "" {
		a.finishReason = chunk.FinishReason
	}
	if chunk.TotalTokens > 0 {
		a.totalTokens = chunk.TotalTokens
	}
	if chunk.ToolCallIndex < 0 {
		return
	}
	call := a.calls[chunk.ToolCallIndex]
	if call == nil {
		call = &agent.Call{Type: agent.FunctionType}
		a.calls[chunk.ToolCallIndex] = call
	}
	if chunk.ToolCallID != "" {
		call.ID = chunk.ToolCallID
	}
	if chunk.ToolCallType != "" {
		call.Type = chunk.ToolCallType
	}
	if chunk.ToolName != "" {
		call.Function.Name = chunk.ToolName
	}
	call.Function.Arguments += chunk.ArgumentsDelta
}

func (a *streamAccumulator) response() agent.Response {
	indices := make([]int, 0, len(a.calls))
	for index := range a.calls {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	calls := make([]agent.Call, 0, len(indices))
	for _, index := range indices {
		calls = append(calls, *a.calls[index])
	}
	return agent.Response{
		Message: agent.Message{
			Role: agent.RoleAssistant, Content: a.content.String(), ToolCalls: calls,
		},
		TotalTokens: a.totalTokens, FinishReason: a.finishReason,
	}
}
