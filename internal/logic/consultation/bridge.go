package consultation

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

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
	preview   map[int]*draftIssue
	step      int
	stepID    string
}

type streamCall struct {
	id, name string
	started  bool
}

type draftIssue struct {
	text    strings.Builder
	pending string
	bytes   int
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
		if delta.Text == "" || delta.IssueIndex >= maxIssues {
			continue
		}
		draft := b.preview[delta.IssueIndex]
		if draft == nil {
			draft = new(draftIssue)
			b.preview[delta.IssueIndex] = draft
		}
		draft.bytes += len(delta.Text)
		if draft.bytes > maxIssueRunes*utf8.UTFMax {
			continue
		}
		text := draft.pending + delta.Text
		complete := strings.TrimRightFunc(text, identifierRune)
		draft.pending = text[len(complete):]
		b.writePreview(delta.IssueIndex, draft, complete)
	}
}

// An identifier may span model chunks. Hold the trailing run of characters
// that can participate in the input redaction patterns until its boundary.
func identifierRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
		strings.ContainsRune("._%+!@ -ſK", r)
}

func (b *streamBridge) writePreview(index int, draft *draftIssue, complete string) {
	if complete == "" {
		return
	}
	text := redact(complete)
	if draft.text.Len() == 0 {
		b.emit.TextStart(index)
	}
	draft.text.WriteString(text)
	b.emit.TextDelta(index, text)
}

func (b *streamBridge) onEvent(event agent.Event) {
	switch event.Kind {
	case agent.EventModelStart:
		b.discardPreview()
		b.extractor = nil
		b.calls = make(map[int]streamCall)
		b.preview = make(map[int]*draftIssue)
		b.step++
		b.stepID = "step-" + strconv.Itoa(b.step)
		b.emit.StartStep(b.stepID, "正在推理与核对依据")
	case agent.EventModel:
		for _, index := range slices.Sorted(maps.Keys(b.preview)) {
			draft := b.preview[index]
			if draft.bytes <= maxIssueRunes*utf8.UTFMax {
				b.writePreview(index, draft, draft.pending)
			}
			draft.pending = ""
			if draft.text.Len() > 0 {
				b.emit.TextEnd(index)
			}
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
		draft := b.preview[index]
		if draft == nil || draft.text.String() != issue.Text {
			return false
		}
	}
	return true
}
