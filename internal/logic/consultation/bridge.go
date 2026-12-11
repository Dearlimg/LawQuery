package consultation

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/deepseek"
)

// streamBridge owns the preview of the current model turn. Only submit_answer
// contributes preview text, and the tool's validated result commits it.
type streamBridge struct {
	emit      *Emitter
	extractor *deepseek.ArgumentTextExtractor
	answerAt  int
	calls     map[int]streamCall
	preview   map[int]*strings.Builder
	step      int
	stepID    string
}

type streamCall struct {
	id, name string
	started  bool
}

func newStreamBridge(emit *Emitter) *streamBridge {
	return &streamBridge{emit: emit}
}

func (b *streamBridge) onChunk(chunk agent.Chunk) {
	index := chunk.ToolCallIndex
	if index < 0 {
		return
	}
	call := b.calls[index]
	if chunk.ToolCallID != "" {
		call.id = chunk.ToolCallID
	}
	if chunk.ToolName != "" {
		call.name = chunk.ToolName
	}
	if !call.started && call.id != "" && call.name != "" {
		b.emit.ToolInputStart(call.id, call.name)
		call.started = true
	}
	b.calls[index] = call
	if call.name == submitAnswer && b.extractor == nil {
		b.answerAt = index
		b.extractor = deepseek.NewArgumentTextExtractor()
	}
	if b.extractor == nil || b.answerAt != index || chunk.ArgumentsDelta == "" {
		return
	}
	for _, delta := range b.extractor.Push(chunk.ArgumentsDelta) {
		if delta.Text == "" {
			continue
		}
		text := b.preview[delta.IssueIndex]
		if text == nil {
			text = new(strings.Builder)
			b.preview[delta.IssueIndex] = text
			b.emit.TextStart(delta.IssueIndex)
		}
		text.WriteString(delta.Text)
		b.emit.TextDelta(delta.IssueIndex, delta.Text)
	}
}

func (b *streamBridge) onEvent(event agent.Event) {
	switch event.Kind {
	case agent.EventModelStart:
		b.discardPreview()
		b.extractor = nil
		b.calls = make(map[int]streamCall)
		b.preview = make(map[int]*strings.Builder)
		b.step++
		b.stepID = "step-" + strconv.Itoa(b.step)
		b.emit.StartStep(b.stepID, "正在推理与核对依据")
	case agent.EventModel:
		for _, index := range slices.Sorted(maps.Keys(b.preview)) {
			b.emit.TextEnd(index)
		}
		b.emit.FinishStep(b.stepID, event.Duration, event.Tokens, event.Code)
	case agent.EventToolStart:
		b.emit.ToolInputAvailable(event.CallID, event.Tool, nil)
	case agent.EventTool:
		b.emit.ToolOutputAvailable(event.CallID, event.Tool, event.Code, event.Duration)
		if event.Tool == submitAnswer && event.Code != status.OK {
			b.discardPreview()
		}
	}
}

func (b *streamBridge) discardPreview() {
	if len(b.preview) == 0 {
		return
	}
	b.emit.Emit(Part{Type: PartTextReset, MessageID: b.emit.MessageID()})
	clear(b.preview)
}

// matchesResult also handles incomplete previews and text normalized by submit_answer.
func (b *streamBridge) matchesResult(result Result) bool {
	if result.StopReason != status.Completed || len(b.preview) == 0 || len(b.preview) != len(result.Issues) {
		return false
	}
	for index, issue := range result.Issues {
		text := b.preview[index]
		if text == nil || text.String() != issue.Text {
			return false
		}
	}
	return true
}
