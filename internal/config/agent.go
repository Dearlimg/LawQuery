package config

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"LawQuery/internal/logic/agent"
)

const (
	maxAgentDuration = time.Minute
	maxModelCalls    = 24
	maxToolCalls     = 48
	maxInputTokens   = 192000
	maxOutputTokens  = 4096
)

var ErrModelKeyMissing = errors.New("DEEPSEEK_API_KEY is required for model verification")

func LoadAgentLimits() (agent.Limits, error) {
	// Consultation budgets include tool context, corrections and independent review.
	limits := agent.Limits{
		Timeout: 45 * time.Second, ModelCalls: 20, ToolCalls: 32, Tokens: 128000, MaxOutput: 2048,
	}
	duration, err := loadModelTimeout(limits.Timeout)
	if err != nil {
		return agent.Limits{}, err
	}
	limits.Timeout = duration

	fields := []struct {
		name    string
		target  *int
		maximum int
	}{
		{name: "AGENT_MAX_MODEL_CALLS", target: &limits.ModelCalls, maximum: maxModelCalls},
		{name: "AGENT_MAX_TOOL_CALLS", target: &limits.ToolCalls, maximum: maxToolCalls},
		{name: "AGENT_MAX_TOTAL_TOKENS", target: &limits.Tokens, maximum: maxInputTokens},
		{name: "AGENT_MAX_OUTPUT_TOKENS", target: &limits.MaxOutput, maximum: maxOutputTokens},
	}
	for _, field := range fields {
		parsed, err := strconv.Atoi(value(field.name, strconv.Itoa(*field.target)))
		if err != nil || parsed <= 0 || parsed > field.maximum {
			return agent.Limits{}, fmt.Errorf("%s must be between 1 and %d", field.name, field.maximum)
		}
		*field.target = parsed
	}
	if limits.Tokens <= limits.MaxOutput {
		return agent.Limits{}, errors.New("AGENT_MAX_TOTAL_TOKENS must exceed AGENT_MAX_OUTPUT_TOKENS")
	}
	return limits, nil
}

func loadModelTimeout(fallback time.Duration) (time.Duration, error) {
	timeout, err := time.ParseDuration(value("DEEPSEEK_TIMEOUT", fallback.String()))
	if err != nil || timeout <= 0 || timeout > maxAgentDuration {
		return 0, fmt.Errorf("DEEPSEEK_TIMEOUT must be positive and at most %s", maxAgentDuration)
	}
	return timeout, nil
}
