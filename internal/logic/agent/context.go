package agent

import "encoding/json"

const (
	modelFramingAllowance = 32
	compactedToolResult   = `{"compacted":true,"hint":"Call the tool again if the result is needed."}`
)

func (r *Runner) request(
	system []Message,
	history [][]Message,
	exchange []Message,
	remaining int,
) (Request, int, int) {
	base := append(append([]Message{}, system...), exchange...)
	reservation := estimate(base) + estimate(r.definitions) + r.limits.MaxOutput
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
	return Request{Messages: messages, Tools: r.definitions, MaxOutput: r.limits.MaxOutput}, reservation, first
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
