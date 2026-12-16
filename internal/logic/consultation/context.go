package consultation

import (
	"encoding/json"
	"slices"
	"strings"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func modelTurn(question string, history []Turn, facts []Fact, calculations []calculationFact) agent.Turn {
	turn := agent.Turn{
		System:   []agent.Message{{Role: agent.RoleSystem, Content: systemPrompt}},
		Question: agent.Message{Role: agent.RoleUser, Content: question},
	}
	if len(calculations) > 0 {
		encoded, _ := json.Marshal(calculations)
		turn.Context = []agent.Message{{Role: agent.RoleUser, Content: factMessageLabel + string(encoded)}}
	}
	groups := make([][]agent.Message, 0, len(facts)+len(history))
	for _, fact := range facts {
		fact.Text = redact(fact.Text)
		encoded, _ := json.Marshal(fact)
		groups = append(groups, []agent.Message{{
			Role: agent.RoleUser, Content: "本事项的历史用户自述，含原消息编号：" + string(encoded),
		}})
	}
	turn.History = append(groups, modelHistory(history)...)
	return turn
}

func modelHistory(history []Turn) [][]agent.Message {
	const maxAnswerContextRunes = 2 * maxIssueRunes
	turns := make([][]agent.Message, 0, len(history))
	recent := 0
	for i := len(history) - 1; i >= 0; i-- {
		turn := history[i]
		if turn.Result.Route != RouteAgent || turn.Result.Status == status.Cancelled {
			continue
		}
		// Failed exchanges with no reply are still in the source ledger.
		if len(turn.Result.Issues) == 0 && (turn.Result.Status == status.RetrievalOnly || turn.Result.Status == status.ServiceUnavailable) {
			continue
		}
		recent++
		if recent > recentTurns {
			break
		}
		group := []agent.Message{{Role: agent.RoleUser, Content: redact(turn.Message)}}
		var replies []string
		for _, item := range turn.Result.Issues {
			if item.Text != "" {
				replies = append(replies, item.Text)
			}
		}
		if len(replies) > 0 {
			text := []rune(redact(strings.Join(replies, "\n")))
			group = append(group, agent.Message{
				Role: agent.RoleAssistant, Content: string(text[:min(len(text), maxAnswerContextRunes)]),
			})
		}
		turns = append(turns, group)
	}
	slices.Reverse(turns)
	return turns
}

type reviewExchange struct {
	User      string `json:"user"`
	Assistant string `json:"assistant"`
}

// Only completed pairs supply discussion context. Exclude account preferences
// and standalone facts, and never use the assistant's text as a factual anchor.
func reviewHistory(groups [][]agent.Message) []reviewExchange {
	history := make([]reviewExchange, 0, recentTurns)
	for _, group := range groups {
		if len(group) != 2 || group[1].Role != agent.RoleAssistant {
			continue
		}
		history = append(history, reviewExchange{
			User: shortReport(group[0].Content), Assistant: shortReport(group[1].Content),
		})
	}
	return history
}
