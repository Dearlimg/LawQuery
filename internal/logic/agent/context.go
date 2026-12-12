package agent

import "encoding/json"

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
