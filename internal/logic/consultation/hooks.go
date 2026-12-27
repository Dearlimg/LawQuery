package consultation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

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

// Count model rounds, not individual calls in a parallel search. A turn with
// any local hit retains all tools, including reading and further investigation.
const maxEmptySearchRounds = 3

func (h *turnHooks) limitEmptySearches(state *runState) {
	var rounds int
	var counted bool
	h.events = append(h.events, func(e agent.Event) {
		if e.Kind == agent.EventModel {
			counted = false
		}
		if e.Kind != agent.EventTool || e.Code != status.OK || counted {
			return
		}
		if e.Tool == searchStatutes || e.Tool == lookupStatute {
			counted = true
			rounds++
		}
	})
	h.before = append(h.before, func(req agent.Request) agent.Request {
		if rounds < maxEmptySearchRounds || len(state.byID) > 0 {
			return req
		}
		// Removing the unused schemas also covers the extra instruction in
		// the request reservation. Leave other sources and calculations available.
		tools := slices.DeleteFunc(slices.Clone(req.Tools), func(d agent.Definition) bool {
			return d.Name == searchStatutes || d.Name == lookupStatute || d.Name == getEvidence
		})
		if len(tools) == len(req.Tools) {
			return req
		}
		req.Tools = tools
		req.Messages = slices.Clone(req.Messages)
		req.Messages[0].Content += "\n法库连续未命中。优先用 submit_answer 给出 guidance，" +
			"直接完成用户要的步骤、清单或话术。只写可操作的内容，不推断法律效果。"
		return req
	})
}

// Report usage, including nested verifier calls, without selecting a tool or
// changing the runner's limits. The runner still owns hard enforcement.
func (h *turnHooks) useBudget(tools []agent.Tool, limits agent.Limits) {
	left := agent.Reserve{ModelCalls: limits.ModelCalls, ToolCalls: limits.ToolCalls, Tokens: limits.Tokens}
	for i := range tools {
		check := tools[i].Check
		if check == nil {
			continue
		}
		tools[i].Check = func(ctx context.Context, payload json.RawMessage, used agent.Result) agent.ToolCheck {
			result := check(ctx, payload, used)
			left.ModelCalls -= result.Usage.ModelCalls
			left.ToolCalls -= result.Usage.ToolCalls
			left.Tokens -= result.Usage.Tokens
			return result
		}
	}
	h.events = append(h.events, func(e agent.Event) {
		switch e.Kind {
		case agent.EventModel:
			left.ModelCalls--
			left.Tokens -= e.Tokens
		case agent.EventTool:
			left.ToolCalls--
		}
	})
	h.before = append(h.before, func(r agent.Request) agent.Request {
		if len(r.Messages) == 0 || r.Messages[0].Role != agent.RoleSystem {
			return r
		}
		hint := fmt.Sprintf("\n含本次及复核的剩余上限（模型次数/工具次数/累计 token）%d/%d/%d。", left.ModelCalls, left.ToolCalls, left.Tokens)
		if len(r.Tools) == 1 && r.Tools[0].Name == submitAnswer {
			hint += "本次仅可提交，单独调用 submit_answer。"
		}
		r.Messages = slices.Clone(r.Messages)
		r.Messages[0].Content += hint
		return r
	})
	// Upper bound on the extra encoded message bytes at configured limits.
	const budgetHintBytes = 192
	h.reserves = append(h.reserves, func() agent.Reserve { return agent.Reserve{Tokens: budgetHintBytes} })
}
