package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const maxToolPayload = 16 << 10

type registeredTool struct {
	Tool
	schema *jsonschema.Schema
}

type Runner struct {
	model       Model
	limits      Limits
	definitions []Definition
	tools       map[string]registeredTool
}

func New(model Model, tools []Tool, limits Limits) (*Runner, error) {
	if model == nil || limits.Timeout <= 0 ||
		min(limits.ModelCalls, limits.ToolCalls, limits.Tokens, limits.MaxOutput) <= 0 {
		return nil, errors.New("agent requires a model and positive limits")
	}
	runner := &Runner{
		model: model, limits: limits,
		definitions: make([]Definition, 0, len(tools)),
		tools:       make(map[string]registeredTool, len(tools)),
	}
	for _, tool := range tools {
		name := tool.Definition.Name
		if _, exists := runner.tools[name]; name == "" || exists || tool.Run == nil {
			return nil, errors.New("tools require a unique name and handler")
		}
		schema, err := jsonschema.UnmarshalJSON(strings.NewReader(string(tool.Definition.Parameters)))
		if err != nil {
			return nil, fmt.Errorf("decode schema for %s: %w", name, err)
		}
		compiler := jsonschema.NewCompiler()
		compiler.UseLoader(noSchemaLoader{})
		const resource = "https://lawquery.local/tool.json"
		if err := compiler.AddResource(resource, schema); err != nil {
			return nil, fmt.Errorf("load schema for %s: %w", name, err)
		}
		compiled, err := compiler.Compile(resource)
		if err != nil {
			return nil, fmt.Errorf("compile schema for %s: %w", name, err)
		}
		tool.Definition.Parameters = slices.Clone(tool.Definition.Parameters)
		runner.tools[name] = registeredTool{Tool: tool, schema: compiled}
		runner.definitions = append(runner.definitions, tool.Definition)
	}
	return runner, nil
}

type noSchemaLoader struct{}

func (noSchemaLoader) Load(string) (any, error) {
	return nil, errors.New("external JSON Schema references are disabled")
}

// Run keeps complete historic exchanges together and always retains the current exchange.
func (r *Runner) Run(
	ctx context.Context,
	current Message,
	history [][]Message,
	observe func(Event),
) (result Result) {
	if observe == nil {
		observe = func(Event) {}
	}
	ctx, cancel := context.WithTimeout(ctx, r.limits.Timeout)
	defer cancel()
	started := time.Now()
	observe(Event{Kind: "start"})
	defer func() {
		observe(Event{Kind: "finish", Code: result.StopReason, Duration: time.Since(started), Tokens: result.Tokens})
	}()

	var system []Message
	if len(history) > 0 && len(history[0]) == 1 && history[0][0].Role == "system" {
		system, history = history[0], history[1:]
	}
	exchange := []Message{current}
	for result.ModelCalls < r.limits.ModelCalls {
		if ctx.Err() != nil {
			result.StopReason = contextStop(ctx)
			return result
		}
		request, reservation, kept := r.request(system, history, exchange, r.limits.Tokens-result.Tokens)
		if reservation > r.limits.Tokens-result.Tokens {
			result.StopReason = "token_budget"
			return result
		}
		history = history[kept:]

		result.ModelCalls++
		started := time.Now()
		response, err := r.model.Complete(ctx, request)
		used := response.TotalTokens
		if used <= 0 {
			used = reservation
		}
		overBudget := used > r.limits.Tokens-result.Tokens
		result.Tokens += min(used, math.MaxInt-result.Tokens)
		code := "ok"
		switch {
		case ctx.Err() != nil:
			code = contextStop(ctx)
		case err != nil:
			code = "model_error"
		case overBudget:
			code = "token_budget"
		}
		observe(Event{Kind: "model", Code: code, Duration: time.Since(started), Tokens: used})
		if code != "ok" {
			result.StopReason = code
			return result
		}

		calls := response.Message.ToolCalls
		if len(calls) == 0 || (response.FinishReason != "" && response.FinishReason != "tool_calls") || !validCalls(calls) {
			result.StopReason = "invalid_model_output"
			return result
		}
		if len(calls) > r.limits.ToolCalls-result.ToolCalls {
			result.StopReason = "tool_budget"
			return result
		}
		response.Message.Role = "assistant"
		exchange = append(exchange, response.Message)
		batchError := r.batchError(calls)

		for _, call := range calls {
			if ctx.Err() != nil {
				result.StopReason = contextStop(ctx)
				return result
			}
			result.ToolCalls++
			started := time.Now()
			var payload json.RawMessage
			var code string
			var terminal bool
			if batchError != "" {
				payload, code, terminal = toolError(batchError)
			} else {
				payload, code, terminal = r.execute(ctx, call)
			}
			observe(Event{Kind: "tool", CallID: call.ID, Tool: call.Function.Name, Code: code, Duration: time.Since(started)})
			if ctx.Err() != nil {
				result.StopReason = contextStop(ctx)
				return result
			}
			if terminal {
				result.StopReason, result.Answer = "completed", payload
				return result
			}
			exchange = append(exchange, Message{Role: "tool", ToolCallID: call.ID, Content: string(payload)})
		}
	}

	result.StopReason = "model_budget"
	return result
}

func validCalls(calls []Call) bool {
	ids := make(map[string]struct{}, len(calls))
	for _, call := range calls {
		if _, exists := ids[call.ID]; call.ID == "" || len(call.ID) > 256 ||
			call.Type != "function" || len(call.Function.Name) > 64 || exists {
			return false
		}
		ids[call.ID] = struct{}{}
	}
	return true
}

func contextStop(ctx context.Context) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timeout"
	}
	return "user_cancelled"
}

func (r *Runner) batchError(calls []Call) string {
	if len(calls) == 1 {
		return ""
	}
	for _, call := range calls {
		if r.tools[call.Function.Name].Terminal {
			return "terminal_must_be_alone"
		}
	}
	return ""
}

func (r *Runner) execute(ctx context.Context, call Call) (json.RawMessage, string, bool) {
	tool, ok := r.tools[call.Function.Name]
	if !ok {
		return toolError("unknown_tool")
	}
	args := call.Function.Arguments
	if len(args) > maxToolPayload {
		return toolError("invalid_arguments")
	}
	decoder := json.NewDecoder(strings.NewReader(args))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil || object == nil {
		return toolError("invalid_arguments")
	}
	if decoder.Decode(new(any)) != io.EOF || tool.schema.Validate(object) != nil {
		return toolError("invalid_arguments")
	}
	result, err := tool.Run(ctx, json.RawMessage(args))
	if err != nil || len(result) > maxToolPayload || !json.Valid(result) {
		return toolError("tool_failed")
	}
	return result, "ok", tool.Terminal
}

func toolError(code string) (json.RawMessage, string, bool) {
	return json.RawMessage(`{"error":"` + code + `"}`), code, false
}
