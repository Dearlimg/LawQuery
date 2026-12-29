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
	// MaxToolPayload limits encoded arguments and results per tool call.
	MaxToolPayload      = 16 << 10
	maxToolCallID       = 256
	maxBatchCalls       = 64 // bound even skipped calls and error replies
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
	terminals   []Definition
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
		if tool.Terminal {
			runner.terminals = append(runner.terminals, tool.Definition)
		}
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
	return r.RunTurn(ctx, legacyTurn(current, history), observe, nil)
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
	return r.RunTurn(ctx, legacyTurn(current, history), observe, onChunk)
}

func legacyTurn(question Message, history [][]Message) Turn {
	turn := Turn{Question: question, History: history}
	if len(history) > 0 && len(history[0]) == 1 && history[0][0].Role == RoleSystem {
		turn.System, turn.History = history[0], history[1:]
	}
	return turn
}

// RunTurn drives streaming and non-streaming models. The value receiver
// keeps per-request budget reservations local to this run.
func (r Runner) RunTurn(
	ctx context.Context,
	turn Turn,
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

	history := turn.History
	exchange := append(slices.Clone(turn.Context), turn.Question)
	var results toolResults
	var lastUsage int
	var terminalAttempts int
	// Limits for model requests are local to this turn. Tool checks can draw
	// from the full budget and report their usage before the next request.
	full := r.limits
	for {
		if turn.Reserve != nil {
			reserved := turn.Reserve()
			r.limits.ModelCalls = full.ModelCalls - clampReserve(reserved.ModelCalls, full.ModelCalls)
			r.limits.ToolCalls = full.ToolCalls - clampReserve(reserved.ToolCalls, full.ToolCalls)
			r.limits.Tokens = full.Tokens - clampReserve(reserved.Tokens, full.Tokens)
		}
		if result.ModelCalls >= r.limits.ModelCalls {
			result.StopReason = status.ModelBudget
			return result
		}
		if ctx.Err() != nil {
			result.StopReason = contextStop(ctx)
			return result
		}
		remainingTools := r.limits.ToolCalls - result.ToolCalls
		if remainingTools <= 0 {
			result.StopReason = status.ToolBudget
			return result
		}
		remaining := r.limits.Tokens - result.Tokens
		lastModelCall := result.ModelCalls+1 == r.limits.ModelCalls
		finalOnly := len(r.terminals) > 0 && (lastModelCall || remainingTools == 1)
		request, reservation, kept, finalOnly := r.prepare(turn.System, history, exchange, &results, remaining, lastUsage, finalOnly)
		if reservation > remaining {
			result.StopReason = status.TokenBudget
			return result
		}
		history = history[kept:]

		response, code := r.modelTurn(ctx, request, reservation, &result, observe, onChunk)
		if code != status.OK {
			result.StopReason = code
			return result
		}

		lastUsage = response.TotalTokens
		calls := response.Message.ToolCalls
		if len(calls) == 0 || (response.FinishReason != "" && response.FinishReason != FinishTools) || !validCalls(calls) {
			result.StopReason = status.InvalidModelOutput
			return result
		}
		canReserve := len(r.terminals) > 0 && !finalOnly
		if len(calls) > maxBatchCalls || (!canReserve && len(calls) > remainingTools) {
			result.StopReason = status.ToolBudget
			return result
		}
		lastModelCall = result.ModelCalls == r.limits.ModelCalls
		finalOnly = finalOnly || (lastModelCall && len(r.terminals) > 0)
		if finalOnly && (len(calls) != 1 || !r.tools[calls[0].Function.Name].Terminal) {
			switch {
			case lastModelCall:
				result.StopReason = status.ModelBudget
			case remainingTools == 1:
				result.StopReason = status.ToolBudget
			default:
				result.StopReason = status.TokenBudget
			}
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
			// Reserve a standalone submission and pair every skipped call without
			// executing it or marking its evidence as read.
			if canReserve && result.ToolCalls == r.limits.ToolCalls-1 {
				payload, _, _ := toolError(status.ToolBudget)
				exchange = append(exchange, Message{Role: RoleTool, ToolCallID: call.ID, Content: string(payload)})
				continue
			}
			result.ToolCalls++
			started := time.Now()
			observe(Event{Kind: EventToolStart, CallID: call.ID, Tool: call.Function.Name})
			var payload json.RawMessage
			var code status.Code
			var terminal bool
			event := Event{Kind: EventTool, CallID: call.ID, Tool: call.Function.Name}
			if batchError != "" {
				payload, code, terminal = toolError(batchError)
			} else {
				tool := r.tools[call.Function.Name]
				if tool.Terminal && tool.Check == nil {
					terminalAttempts++
				}
				payload, code, terminal = r.execute(ctx, call, &event)
				if code == status.OK && tool.Check != nil {
					check := tool.Check(ctx, payload, result)
					payload, code, terminal = check.apply(&result, full, payload, terminal)
				}
			}
			event.Code, event.Duration = code, time.Since(started)
			observe(event)
			if ctx.Err() != nil {
				result.StopReason = contextStop(ctx)
				return result
			}
			if result.StopReason != "" {
				return result
			}
			if terminal {
				result.StopReason, result.Answer = status.Completed, payload
				return result
			}
			if terminalAttempts >= maxTerminalAttempts || (lastModelCall && r.tools[call.Function.Name].Terminal) {
				result.StopReason = status.TerminalRejected
				return result
			}
			if code == status.OK {
				results.pending = append(results.pending, toolResult{index: len(exchange), tool: r.tools[call.Function.Name].Tool})
			}
			exchange = append(exchange, Message{Role: RoleTool, ToolCallID: call.ID, Content: string(payload)})
		}
	}
}

func clampReserve(n, total int) int {
	return max(0, min(n, total-1))
}

func (check ToolCheck) apply(result *Result, full Limits, payload json.RawMessage, terminal bool) (json.RawMessage, status.Code, bool) {
	result.ModelCalls += check.Usage.ModelCalls
	result.ToolCalls += check.Usage.ToolCalls
	result.Tokens += min(check.Usage.Tokens, math.MaxInt-result.Tokens)
	switch {
	case result.Tokens > full.Tokens:
		result.StopReason = status.TokenBudget
	case result.ModelCalls > full.ModelCalls:
		result.StopReason = status.ModelBudget
	case result.ToolCalls > full.ToolCalls:
		result.StopReason = status.ToolBudget
	case check.Stop != "":
		result.StopReason = check.Stop
	}
	if result.StopReason != "" {
		return toolError(result.StopReason)
	}
	if len(check.Feedback) == 0 {
		return payload, status.OK, terminal
	}
	if len(check.Feedback) > MaxToolPayload || !json.Valid(check.Feedback) {
		return toolError(status.ToolFailed)
	}
	if terminal {
		return check.Feedback, status.NeedsReview, false
	}
	return check.Feedback, status.OK, false
}

// ModelHTTPError carries only the upstream status, never the response body.
type ModelHTTPError int

func (e ModelHTTPError) Error() string { return fmt.Sprintf("model returned HTTP %d", int(e)) }

func providerStatus(err error) int {
	var code ModelHTTPError
	if errors.As(err, &code) {
		return int(code)
	}
	return 0
}

func (r *Runner) modelTurn(ctx context.Context, request Request, reservation int, result *Result, observe func(Event), onChunk func(Chunk)) (Response, status.Code) {
	streaming, ok := r.model.(StreamingModel)
	if !ok || onChunk == nil {
		response, code, _ := r.modelAttempt(ctx, request, reservation, result, observe, r.model.Complete)
		return response, code
	}
	streamed := false
	response, code, err := r.modelAttempt(ctx, request, reservation, result, observe, func(ctx context.Context, request Request) (Response, error) {
		return streaming.Stream(ctx, request, func(chunk Chunk) {
			streamed = true
			onChunk(chunk)
		})
	})
	switch providerStatus(err) {
	case 401, 402, 403, 429:
		// Changing transport cannot repair access or quota failures.
		return response, code
	}
	if code != status.ModelError || streamed || response.TotalTokens > 0 || errors.Is(err, ErrModelAccounting) {
		return response, code
	}
	if ctx.Err() != nil {
		return response, contextStop(ctx)
	}
	if result.ModelCalls >= r.limits.ModelCalls {
		return response, status.ModelBudget
	}
	if result.ModelCalls+1 == r.limits.ModelCalls && len(r.terminals) > 0 {
		request.Tools = r.terminals
		reservation = EstimateRequest(request)
	}
	if reservation > r.limits.Tokens-result.Tokens {
		return response, status.TokenBudget
	}
	response, code, _ = r.modelAttempt(ctx, request, reservation, result, observe, r.model.Complete)
	return response, code
}

func (r *Runner) modelAttempt(ctx context.Context, request Request, reservation int, result *Result, observe func(Event), invoke func(context.Context, Request) (Response, error)) (Response, status.Code, error) {
	result.ModelCalls++
	observe(Event{Kind: EventModelStart, Code: status.OK})
	started := time.Now()
	response, err := invoke(ctx, request)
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
	case errors.Is(err, status.ErrQuotaExhausted):
		code = status.QuotaExhausted
	case err != nil:
		code = status.ModelError
	case overBudget:
		code = status.TokenBudget
	}
	observe(Event{Kind: EventModel, ProviderStatus: providerStatus(err), Code: code, Duration: time.Since(started), Tokens: used})
	return response, code, err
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
		if tool := r.tools[call.Function.Name]; tool.Terminal || tool.Check != nil {
			return status.TerminalMustBeAlone
		}
	}
	return ""
}

func (r *Runner) execute(ctx context.Context, call Call, event *Event) (json.RawMessage, status.Code, bool) {
	tool, ok := r.tools[call.Function.Name]
	if !ok {
		return toolError(status.UnknownTool)
	}
	args := call.Function.Arguments
	if len(args) > MaxToolPayload {
		event.ValidationRule = "payload_size"
		return toolError(status.InvalidArguments)
	}
	decoder := json.NewDecoder(strings.NewReader(args))
	decoder.UseNumber()
	var object map[string]any
	if decoder.Decode(&object) != nil || object == nil || decoder.Decode(new(any)) != io.EOF {
		event.ValidationRule = "json_object"
		return toolError(status.InvalidArguments)
	}
	if err := tool.schema.Validate(object); err != nil {
		// Only the trusted schema location and keyword, never instance data.
		var v *jsonschema.ValidationError
		if errors.As(err, &v) {
			for len(v.Causes) > 0 {
				v = v.Causes[0]
			}
			_, path, _ := strings.Cut(v.SchemaURL, "#")
			event.ValidationRule = path + "/" + strings.Join(v.ErrorKind.KeywordPath(), "/")
		}
		return toolError(status.InvalidArguments)
	}
	result, err := tool.Run(ctx, json.RawMessage(args))
	var rejected Rejection
	if errors.As(err, &rejected) {
		if rejected.Hint != "" {
			payload, _ := json.Marshal(map[string]string{"error": string(rejected.Code), "hint": rejected.Hint})
			if len(payload) <= MaxToolPayload {
				return payload, rejected.Code, false
			}
		}
		return toolError(rejected.Code)
	}
	if err != nil || len(result) > MaxToolPayload || !json.Valid(result) {
		return toolError(status.ToolFailed)
	}
	return result, status.OK, tool.Terminal
}

func toolError(code status.Code) (json.RawMessage, status.Code, bool) {
	payload, _ := json.Marshal(map[string]status.Code{"error": code})
	return payload, code, false
}
