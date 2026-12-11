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

	"LawQuery/internal/status"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	maxToolPayload      = 16 << 10
	maxToolCallID       = 256
	maxToolName         = 64
	maxTerminalAttempts = 2

	EventStart      = "start"
	EventModelStart = "model_start"
	EventModel      = "model"
	EventToolStart  = "tool_start"
	EventTool       = "tool"
	EventFinish     = "finish"
)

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
) Result {
	return r.run(ctx, current, history, observe, nil)
}

// RunStream 在模型支持流式时逐块回调 onChunk，让调用方把生成过程实时推给前端。
// 模型不支持流式、或流尚未开始就失败时，自动降级为 Complete，语义与 Run 一致。
func (r *Runner) RunStream(
	ctx context.Context,
	current Message,
	history [][]Message,
	observe func(Event),
	onChunk func(Chunk),
) Result {
	return r.run(ctx, current, history, observe, onChunk)
}

func (r *Runner) run(
	ctx context.Context,
	current Message,
	history [][]Message,
	observe func(Event),
	onChunk func(Chunk),
) (result Result) {
	if observe == nil {
		observe = func(Event) {}
	}
	ctx, cancel := context.WithTimeout(ctx, r.limits.Timeout)
	defer cancel()
	started := time.Now()
	observe(Event{Kind: EventStart, Code: status.OK})
	defer func() {
		observe(Event{Kind: EventFinish, Code: result.StopReason, Duration: time.Since(started), Tokens: result.Tokens})
	}()

	var system []Message
	if len(history) > 0 && len(history[0]) == 1 && history[0][0].Role == RoleSystem {
		system, history = history[0], history[1:]
	}
	exchange := []Message{current}
	var terminalAttempts int
	for result.ModelCalls < r.limits.ModelCalls {
		if ctx.Err() != nil {
			result.StopReason = contextStop(ctx)
			return result
		}
		request, reservation, kept := r.request(system, history, exchange, r.limits.Tokens-result.Tokens)
		if reservation > r.limits.Tokens-result.Tokens {
			result.StopReason = status.TokenBudget
			return result
		}
		history = history[kept:]

		result.ModelCalls++
		observe(Event{Kind: EventModelStart, Code: status.OK})
		started := time.Now()
		var response Response
		var err error
		streamed := false
		if streaming, ok := r.model.(StreamingModel); ok && onChunk != nil {
			wrapped := func(chunk Chunk) {
				streamed = true
				onChunk(chunk)
			}
			response, err = streaming.Stream(ctx, request, wrapped)
			if err != nil && !streamed && ctx.Err() == nil && !errors.Is(err, status.ErrQuotaExhausted) {
				// 流还没开始就失败：退回一次性 Complete，功能不丢，仅体验降级。
				response, err = r.model.Complete(ctx, request)
			}
		} else {
			response, err = r.model.Complete(ctx, request)
		}
		used := response.TotalTokens
		if used <= 0 {
			used = reservation
		}
		overBudget := used > r.limits.Tokens-result.Tokens
		result.Tokens += min(used, math.MaxInt-result.Tokens)
		code := status.OK
		switch {
		case ctx.Err() != nil:
			code = contextStop(ctx)
		case err != nil:
			code = status.ModelError
			if errors.Is(err, status.ErrQuotaExhausted) {
				code = status.QuotaExhausted
			}
		case overBudget:
			code = status.TokenBudget
		}
		observe(Event{Kind: EventModel, Code: code, Duration: time.Since(started), Tokens: used})
		if code != status.OK {
			result.StopReason = code
			return result
		}

		calls := response.Message.ToolCalls
		if len(calls) == 0 || (response.FinishReason != "" && response.FinishReason != FinishTools) || !validCalls(calls) {
			result.StopReason = status.InvalidModelOutput
			return result
		}
		if len(calls) > r.limits.ToolCalls-result.ToolCalls {
			result.StopReason = status.ToolBudget
			return result
		}
		response.Message.Role = RoleAssistant
		exchange = append(exchange, response.Message)
		batchError := r.batchError(calls)

		for _, call := range calls {
			if ctx.Err() != nil {
				result.StopReason = contextStop(ctx)
				return result
			}
			result.ToolCalls++
			started := time.Now()
			observe(Event{Kind: EventToolStart, CallID: call.ID, Tool: call.Function.Name})
			var payload json.RawMessage
			var code status.Code
			var terminal bool
			if batchError != "" {
				payload, code, terminal = toolError(batchError)
			} else {
				if r.tools[call.Function.Name].Terminal {
					terminalAttempts++
				}
				payload, code, terminal = r.execute(ctx, call)
			}
			observe(Event{Kind: EventTool, CallID: call.ID, Tool: call.Function.Name, Code: code, Duration: time.Since(started)})
			if ctx.Err() != nil {
				result.StopReason = contextStop(ctx)
				return result
			}
			if terminal {
				result.StopReason, result.Answer = status.Completed, payload
				return result
			}
			if terminalAttempts >= maxTerminalAttempts {
				result.StopReason = status.TerminalRejected
				return result
			}
			exchange = append(exchange, Message{Role: RoleTool, ToolCallID: call.ID, Content: string(payload)})
		}
	}

	result.StopReason = status.ModelBudget
	return result
}

func validCalls(calls []Call) bool {
	ids := make(map[string]struct{}, len(calls))
	for _, call := range calls {
		if _, exists := ids[call.ID]; call.ID == "" || len(call.ID) > maxToolCallID ||
			call.Type != FunctionType || len(call.Function.Name) > maxToolName || exists {
			return false
		}
		ids[call.ID] = struct{}{}
	}
	return true
}

func contextStop(ctx context.Context) status.Code {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return status.Timeout
	}
	return status.UserCancelled
}

func (r *Runner) batchError(calls []Call) status.Code {
	if len(calls) == 1 {
		return ""
	}
	for _, call := range calls {
		if r.tools[call.Function.Name].Terminal {
			return status.TerminalMustBeAlone
		}
	}
	return ""
}

func (r *Runner) execute(ctx context.Context, call Call) (json.RawMessage, status.Code, bool) {
	tool, ok := r.tools[call.Function.Name]
	if !ok {
		return toolError(status.UnknownTool)
	}
	args := call.Function.Arguments
	if len(args) > maxToolPayload {
		return toolError(status.InvalidArguments)
	}
	decoder := json.NewDecoder(strings.NewReader(args))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil || object == nil {
		return toolError(status.InvalidArguments)
	}
	if decoder.Decode(new(any)) != io.EOF || tool.schema.Validate(object) != nil {
		return toolError(status.InvalidArguments)
	}
	result, err := tool.Run(ctx, json.RawMessage(args))
	var rejected Rejection
	if errors.As(err, &rejected) {
		return toolError(rejected.Code)
	}
	if err != nil || len(result) > maxToolPayload || !json.Valid(result) {
		return toolError(status.ToolFailed)
	}
	return result, status.OK, tool.Terminal
}

func toolError(code status.Code) (json.RawMessage, status.Code, bool) {
	payload, _ := json.Marshal(map[string]status.Code{"error": code})
	return payload, code, false
}
