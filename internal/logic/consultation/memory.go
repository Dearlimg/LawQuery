package consultation

import (
	"encoding/json"
	"slices"
	"strings"

	"LawQuery/internal/logic/agent"
)

const (
	AccountMemory      = "account"
	ConversationMemory = "conversation"
	MaxPreferenceRunes = 120
)

func IsPreference(kind string) bool {
	switch kind {
	case "language", "tone", "detail", "structure":
		return true
	}
	return false
}

type Preference struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type MemorySuggestion struct {
	Kind  string `json:"kind"`
	Scope string `json:"scope"`
	Quote string `json:"quote"`
}

// Suggestions are inert excerpts. Only the authenticated confirmation endpoint can persist them.
func checkedSuggestion(question string, suggestion *MemorySuggestion, preferences []Preference) *MemorySuggestion {
	if suggestion == nil {
		return nil
	}
	quote := strings.TrimSpace(suggestion.Quote)
	switch suggestion.Scope {
	case AccountMemory:
		existing := Preference{Kind: suggestion.Kind, Text: quote}
		if !IsPreference(suggestion.Kind) || slices.Contains(preferences, existing) {
			return nil
		}
	case ConversationMemory:
		if suggestion.Kind != "fact" {
			return nil
		}
	default:
		return nil
	}
	if !validText(quote, MaxPreferenceRunes) || !strings.Contains(question, quote) {
		return nil
	}
	if redact(quote) != quote || strings.Contains(quote, "[已隐去]") {
		return nil
	}
	return &MemorySuggestion{Scope: suggestion.Scope, Kind: suggestion.Kind, Quote: quote}
}

func bindPreferences(turn *agent.Turn, preferences []Preference) {
	turn.System[0].Content += "\n" + memoryPrompt
	// Keep untrusted preferences out of the system prompt and the matter/review ledgers.
	// Whole entries can fall out of the budget before the current question.
	groups := make([][]agent.Message, 0, len(preferences)+len(turn.History))
	for _, preference := range preferences {
		preference.Text = redact(preference.Text)
		if !IsPreference(preference.Kind) || !validText(preference.Text, MaxPreferenceRunes) {
			continue
		}
		raw, _ := json.Marshal(preference)
		groups = append(groups, []agent.Message{{Role: agent.RoleUser, Content: "账号表达偏好（仅供参考）：" + string(raw)}})
	}
	turn.History = append(groups, turn.History...)
}
