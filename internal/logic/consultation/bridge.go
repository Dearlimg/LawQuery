package consultation

import (
	"strconv"

	"LawQuery/internal/logic/agent"
	"LawQuery/pkg/deepseek"
)

// streamBridge 把模型中立的 agent.Chunk 映射为业务侧 typed part。
//
// 关键取舍：本项目用 submit_answer 工具原子提交「答案 + 引用 + 状态」，
// 以便在法律咨询场景强制校验引用必须来自本轮已查阅的语料。真机实测显示
// stream:true 下该工具的 arguments 是逐 token 到达的，因此用增量解析器
// 从 issues[N].text 实时抽出正文，映射为标准的 text-delta part；
// 前端与事件协议层完全不知道正文来自工具参数，呈现与 Codex/Vercel 一致。
type streamBridge struct {
	emit      *Emitter
	extractor *deepseek.ArgumentTextExtractor
	names     map[int]string
	ids       map[int]string
	started   map[int]bool
	step      int
	stepID    string
	stepOpen  bool
	reasoning bool
	streamed  *bool
}

func newStreamBridge(emit *Emitter, streamed *bool) *streamBridge {
	return &streamBridge{
		emit: emit, extractor: deepseek.NewArgumentTextExtractor(),
		names: make(map[int]string), ids: make(map[int]string),
		started: make(map[int]bool), streamed: streamed,
	}
}

func (b *streamBridge) onChunk(chunk agent.Chunk) {
	if !b.stepOpen {
		b.step++
		b.stepID = "step-" + strconv.Itoa(b.step)
		b.stepOpen = true
		b.emit.StartStep(b.stepID, "正在推理与核对依据")
	}
	if chunk.Reasoning != "" {
		if !b.reasoning {
			b.reasoning = true
			b.emit.ReasoningStart("reasoning-1")
		}
		b.emit.ReasoningDelta("reasoning-1", chunk.Reasoning)
	}
	// 模型直接输出的正文（不带工具时）：同样归一为 text-delta。
	if chunk.Content != "" {
		if !b.started[0] {
			b.emit.TextStart(0)
			b.started[0] = true
		}
		b.emit.TextDelta(0, chunk.Content)
		*b.streamed = true
	}
	if chunk.ToolCallIndex < 0 {
		return
	}
	index := chunk.ToolCallIndex
	if chunk.ToolCallID != "" {
		b.ids[index] = chunk.ToolCallID
	}
	if chunk.ToolName != "" {
		b.names[index] = chunk.ToolName
		b.emit.ToolInputStart(b.ids[index], chunk.ToolName)
	}
	if chunk.ArgumentsDelta == "" {
		return
	}
	b.emit.ToolInputDelta(b.ids[index], chunk.ArgumentsDelta)
	if b.names[index] != submitAnswer {
		return
	}
	for _, delta := range b.extractor.Push(chunk.ArgumentsDelta) {
		if delta.Done {
			b.emit.TextEnd(delta.IssueIndex)
			continue
		}
		if !b.started[delta.IssueIndex] {
			b.emit.TextStart(delta.IssueIndex)
			b.started[delta.IssueIndex] = true
		}
		b.emit.TextDelta(delta.IssueIndex, delta.Text)
		*b.streamed = true
	}
}

func (b *streamBridge) onEvent(event agent.Event) {
	switch event.Kind {
	case agent.EventModel:
		if b.stepOpen {
			b.emit.FinishStep(b.stepID, event.Duration, event.Tokens)
			b.stepOpen = false
		}
		if b.reasoning {
			b.emit.ReasoningEnd("reasoning-1", event.Tokens)
			b.reasoning = false
		}
	case agent.EventToolStart:
		// 参数完整、即将执行：不回显入参原文，避免 PII 与语料长文本进入事件流。
		b.emit.ToolInputAvailable(event.CallID, event.Tool, nil)
	case agent.EventTool:
		b.emit.ToolOutputAvailable(event.CallID, event.Tool, event.Code, event.Duration)
	}
}
