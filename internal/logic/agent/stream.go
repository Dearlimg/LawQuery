package agent

import (
	"context"
	"errors"
)

// ErrModelAccounting prevents a second provider call when usage accounting fails.
var ErrModelAccounting = errors.New("model usage accounting failed")

// Chunk 是模型流式响应的中立增量，由具体模型客户端（如 pkg/deepseek）解码产出。
// 字段命名对齐 OpenAI/DeepSeek 的 delta 语义，但不含任何平台私有结构。
//
// ToolCallIndex 用于把分片归到同一次工具调用（业界用 index / toolCallId 关联）：
// id 与 name 只出现在首片，后续片只有 index + arguments 增量。
type Chunk struct {
	Content          string
	Reasoning        string
	ToolCallIndex    int // -1 表示本块不是工具参数增量
	ToolCallID       string
	ToolCallType     string
	ToolName         string
	ArgumentsDelta   string
	FinishReason     string
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
}

// StreamingModel 是可选能力：模型支持 stream:true。
// Runner 通过类型断言检测；不支持时自动回退到 Complete，
// 因此测试替身（只实现 Complete）与既有断言完全不受影响。
type StreamingModel interface {
	Model
	Stream(context.Context, Request, func(Chunk)) (Response, error)
}
