package config

import "testing"

func TestConsultationLimits(t *testing.T) {
	for _, name := range []string{"AGENT_MAX_MODEL_CALLS", "AGENT_MAX_TOOL_CALLS", "AGENT_MAX_TOTAL_TOKENS", "AGENT_MAX_OUTPUT_TOKENS"} {
		t.Setenv(name, "")
	}
	l, err := LoadAgentLimits()
	if err != nil || l.ModelCalls < 14 || l.ToolCalls < 24 || l.Tokens < 96000 || l.MaxOutput < 2048 {
		t.Fatal(l, err)
	}
	t.Setenv("AGENT_MAX_TOTAL_TOKENS", "64000")
	l, err = LoadAgentLimits()
	if err != nil || l.Tokens != 64000 {
		t.Fatal(l, err)
	}
	t.Setenv("AGENT_MAX_TOTAL_TOKENS", "9999999")
	if _, err := LoadAgentLimits(); err == nil {
		t.Error("unbounded")
	}
}
