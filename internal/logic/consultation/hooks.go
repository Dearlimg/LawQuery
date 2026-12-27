package consultation

import (
	"context"
	"encoding/json"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

// turnHooks composes request-scoped extensions using only public runner seams.
// Callbacks run synchronously in registration order. No state is shared between turns.
type turnHooks struct {
	before   []func(agent.Request) agent.Request
	events   []func(agent.Event)
	reserves []func() agent.Reserve
	reason   status.Code
	allowed  map[string]bool
}

// A model can repeat a tool call from an earlier exchange. Authorize against
// the exact request sent on this attempt, including non-streaming retries.
func (h *turnHooks) guardTools(tools []agent.Tool) {
	h.allowed = make(map[string]bool, len(tools))
	for i := range tools {
		name, run := tools[i].Definition.Name, tools[i].Run
		tools[i].Run = func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			if !h.allowed[name] {
				return nil, agent.Rejection{Code: status.ToolUnavailable,
					Hint: "本次未开放该工具。请从当前工具列表中选择，已有足够信息时单独调用 submit_answer。"}
			}
			return run(ctx, raw)
		}
	}
}

func (h *turnHooks) useCorrections(tools []agent.Tool, cancel context.CancelFunc) {
	c := newCorrectionHooks(tools, func() {
		h.reason = status.ToolCorrectionLimit
		cancel()
	})
	h.before = append(h.before, c.beforeModel)
	h.events = append(h.events, c.observe)
	h.reserves = append(h.reserves, c.reserve)
}

func (h *turnHooks) beforeModel(req agent.Request) agent.Request {
	for _, fn := range h.before {
		req = fn(req)
	}
	if h.allowed != nil {
		clear(h.allowed)
		for _, d := range req.Tools {
			h.allowed[d.Name] = true
		}
	}
	return req
}

func (h *turnHooks) observe(e agent.Event) {
	for _, fn := range h.events {
		fn(e)
	}
}

func (h *turnHooks) reserve() agent.Reserve {
	var sum agent.Reserve
	for _, fn := range h.reserves {
		r := fn()
		sum.ModelCalls += r.ModelCalls
		sum.ToolCalls += r.ToolCalls
		sum.Tokens += r.Tokens
	}
	return sum
}

type hookedModel struct {
	agent.Model
	hooks *turnHooks
}

func (m hookedModel) Complete(ctx context.Context, r agent.Request) (agent.Response, error) {
	return m.Model.Complete(ctx, m.hooks.beforeModel(r))
}

type hookedStream struct {
	hookedModel
	stream agent.StreamingModel
}

func (m hookedStream) Stream(ctx context.Context, r agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
	return m.stream.Stream(ctx, m.hooks.beforeModel(r), emit)
}

func (h *turnHooks) wrap(model agent.Model) agent.Model {
	wrapped := hookedModel{Model: model, hooks: h}
	if stream, ok := model.(agent.StreamingModel); ok {
		return hookedStream{hookedModel: wrapped, stream: stream}
	}
	return wrapped
}
