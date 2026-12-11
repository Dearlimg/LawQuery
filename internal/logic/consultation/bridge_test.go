package consultation

import (
	"context"
	"strings"
	"testing"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

type streamModelFunc func(context.Context, agent.Request, func(agent.Chunk)) (agent.Response, error)

func (f streamModelFunc) Stream(ctx context.Context, req agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
	return f(ctx, req, emit)
}

func (f streamModelFunc) Complete(ctx context.Context, req agent.Request) (agent.Response, error) {
	return f(ctx, req, func(agent.Chunk) {})
}

func TestStreamDiscardsRejectedDraftBeforeCorrectedAnswer(t *testing.T) {
	for _, retry := range []string{"accepted", "rejected"} {
		t.Run(retry, func(t *testing.T) {
			round := 0
			model := streamModelFunc(func(_ context.Context, req agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
				round++
				emit(agent.Chunk{ToolCallIndex: -1, Content: "unverified prose", Reasoning: "raw reasoning"})
				arguments := `{"issues":[{"status":"answered","text":"旧草稿","citation_ids":["unknown"]}]}`
				if round == 2 && retry == "accepted" {
					arguments = `{"issues":[{"status":"needs_clarification","text":"请补充日期","citation_ids":[]}]}`
				}
				id := "first"
				if round == 2 {
					id = "second"
					if last := req.Messages[len(req.Messages)-1]; last.ToolCallID != "first" || !strings.Contains(last.Content, string(status.InvalidCitation)) {
						t.Fatalf("missing rejected tool result: %+v", last)
					}
				}
				emit(agent.Chunk{ToolCallIndex: 0, ToolCallID: id})
				emit(agent.Chunk{ToolCallIndex: 0, ToolName: submitAnswer, ArgumentsDelta: arguments[:24]})
				emit(agent.Chunk{ToolCallIndex: 0, ArgumentsDelta: arguments[24:]})
				return invoke(id, submitAnswer, arguments), nil
			})
			var visible string
			var resets, ends, steps, tools int
			emitter := NewEmitter("test", func(_ int64, p Part) {
				switch p.Type {
				case PartTextReset:
					resets++
					visible = ""
				case PartTextDelta:
					visible += p.Delta
				case PartTextEnd:
					ends++
				case PartStartStep:
					steps++
				case PartToolInputStart:
					tools++
				case PartToolInputDelta, PartReasoningDelta:
					t.Errorf("unexpected raw stream data: %+v", p)
				}
			})
			svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil)
			result, _ := svc.RunWithEvents(t.Context(), Input{Message: "合成咨询问题"}, nil, emitter)
			if len(result.Issues) != 1 || visible != result.Issues[0].Text || visible == "" {
				t.Fatalf("visible text %q disagrees with final result: %+v", visible, result)
			}
			wantResets := 1
			if retry == "rejected" {
				wantResets = 2
			}
			if resets != wantResets || steps != 2 || tools != 2 || ends != wantResets+1 {
				t.Fatalf("unexpected lifecycle: resets=%d steps=%d tool starts=%d ends=%d", resets, steps, tools, ends)
			}
			if retry == "accepted" && result.StopReason != status.Completed {
				t.Fatalf("corrected answer was rejected: %+v", result)
			}
		})
	}
}

func TestStreamRedactsIdentifiersAcrossDraftChunks(t *testing.T) {
	fragments := []string{
		`{"issues":[{"status":"needs_clarification","text":"请核实。邮箱 de`,
		`mo@example`,
		`.com，电话 +86 13800`,
		`138000","citation_ids":[]}]}`,
	}
	var text strings.Builder
	model := streamModelFunc(func(_ context.Context, _ agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
		emit(agent.Chunk{ToolCallIndex: 0, ToolCallID: "answer", ToolName: submitAnswer})
		for _, fragment := range fragments {
			emit(agent.Chunk{ToolCallIndex: 0, ArgumentsDelta: fragment})
		}
		return invoke("answer", submitAnswer, strings.Join(fragments, "")), nil
	})
	emitter := NewEmitter("test", func(_ int64, p Part) {
		if p.Type == PartTextReset {
			t.Error("an accepted, redacted draft should not need a reset")
		}
		if p.Type == PartTextDelta {
			text.WriteString(p.Delta)
		}
	})
	result, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).RunWithEvents(t.Context(), Input{Message: "测试"}, nil, emitter)
	const want = "请核实。邮箱 [已隐去]，电话 [已隐去]"
	if text.String() != want || len(result.Issues) != 1 || result.Issues[0].Text != want {
		t.Fatalf("draft = %q, final = %+v", text.String(), result.Issues)
	}
}
