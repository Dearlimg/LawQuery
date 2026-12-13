package agent

import (
	"encoding/json"

	"LawQuery/internal/status"
)

const (
	modelFramingAllowance = 32
	compactedToolResult   = `{"compacted":true,"hint":"Call the tool again if the result is needed."}`
)

func buildRequest(
	system []Message,
	history [][]Message,
	exchange []Message,
	definitions []Definition,
	maxOutput int,
	remaining int,
) (Request, int, int) {
	base := append(append([]Message{}, system...), exchange...)
	reservation := estimate(base) + estimate(definitions) + maxOutput
	first := len(history)
	for first > 0 {
		cost := estimate(history[first-1])
		if cost > remaining-reservation {
			break
		}
		first--
		reservation += cost
	}

	messages := append([]Message{}, system...)
	for _, turn := range history[first:] {
		messages = append(messages, turn...)
	}
	messages = append(messages, exchange...)
	return Request{Messages: messages, Tools: definitions, MaxOutput: maxOutput}, reservation, first
}

// EstimateRequest estimates input and maximum output tokens.
func EstimateRequest(request Request) int {
	return estimate(request.Messages) + estimate(request.Tools) + request.MaxOutput
}

func estimate(value any) int {
	data, _ := json.Marshal(value)
	// Charge one token per wire byte plus framing as a conservative input reservation.
	return len(data) + modelFramingAllowance
}

// Soft target for repeated input, independent of the hard cumulative token limit.
// Only old, replaceable results are shortened to reach this target.
const compactAt = 24000

type toolResult struct {
	index int
	tool  Tool
}

type toolResults struct {
	pending, replayable, evidence []toolResult
}

// Keep call IDs in place. Older search results go first, then older full
// evidence only if necessary. Never slice a JSON message or a statute.
func (r *Runner) prepare(system []Message, history [][]Message, exchange []Message, results *toolResults, remaining, lastUsage int, finalOnly bool) (Request, int, int, bool) {
	var req Request
	var cost, first int
	build := func() {
		definitions := r.definitions
		if finalOnly {
			definitions = r.terminals
		}
		req, cost, first = buildRequest(system, history, exchange, definitions, r.limits.MaxOutput, min(remaining, compactAt))
	}
	build()
	compact := func(queue *[]toolResult, target int) {
		for cost > target && len(*queue) > 0 {
			entry := (*queue)[0]
			*queue = (*queue)[1:]
			msg := &exchange[entry.index]
			summary := compactedToolResult
			if entry.tool.Compact != nil {
				summary = entry.tool.Compact(json.RawMessage(msg.Content))
			}
			if len(summary) < len(msg.Content) {
				msg.Content = summary
				build()
			}
		}
	}
	compact(&results.replayable, min(remaining, compactAt))
	compact(&results.evidence, remaining)
	// Use the last measured call to anticipate the cost of another round.
	// Rejections also need a final opportunity to correct their submission.
	if cost > remaining-max(0, lastUsage) && (lastUsage > 0 || len(results.pending) > 0) && len(r.terminals) > 0 && !finalOnly {
		finalOnly = true
		build()
	}
	// A parallel batch can exceed the next request even though each tool
	// respected MaxToolPayload. Drop whole results in reverse priority order.
	for i := len(results.pending) - 1; cost > remaining && i >= 0; i-- {
		entry := results.pending[i]
		if entry.tool.OnSuccess == nil {
			continue
		}
		msg := &exchange[entry.index]
		skipped, _, _ := toolError(status.TokenBudget)
		if len(msg.Content) <= len(skipped) {
			continue
		}
		msg.Content = string(skipped)
		results.pending = append(results.pending[:i], results.pending[i+1:]...)
		build()
	}
	if cost <= remaining {
		for _, entry := range results.pending {
			if entry.tool.OnSuccess != nil {
				entry.tool.OnSuccess(json.RawMessage(exchange[entry.index].Content))
			}
			if entry.tool.Replayable {
				results.replayable = append(results.replayable, entry)
			} else if entry.tool.Compact != nil {
				results.evidence = append(results.evidence, entry)
			}
		}
	}
	results.pending = nil
	return req, cost, first, finalOnly
}
