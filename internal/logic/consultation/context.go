package consultation

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

var materialFollowup = regexp.MustCompile(
	`^(?:那|请问|我|那我)?(?:还|也)?(?:要|需要|得|应该)?(?:准备|携带|带|提交|提供)?(?:什么|哪些|啥)?(?:证据|证明材料|材料|证件|身份证(?:明|件)?|复印件)(?:要带|要交|需要带|要准备|怎么准备|怎么交|呢|吗|啊|么|[？?。！!\s])*$`,
)

var answerFeedback = regexp.MustCompile(`^(?:请|麻烦)?(?:你)?(?:给我)?(?:说人话|说白了|说简单点|简单说说|通俗点|用大白话(?:说|解释)(?:一下)?|(?:你的|这个|刚才的)?(?:输出|回答|答复)(?:好像|似乎)?(?:有问题|不对|跑题了)|重新回答|再说一遍|(?:回答|答复|答案)呢)[啊吧呢。！？?!\s]*$`)

var reviewFeedback = regexp.MustCompile(
	`^(?:(?:你|您)(?:的)?|这个|刚才的|上次的)?(?:回答|答复|说的|建议|结论)?(?:真的|到底)?(?:可不可信|可(?:信|靠)|靠不靠谱|靠谱|准确|对不对|确定|有依据)(?:不|吗|么|嘛|啊|呢)?[？?。！!\s]*$`,
)
var adviceFeedback = regexp.MustCompile(
	`^(?:我要的是(?:具体|实际|可行的)?建议|给我(?:点|些|一个)?(?:具体|实际|可行的)?建议|那我(?:现在|接下来)?(?:该|应该)?怎么做|具体怎么做)[啊吧呢。！？?!\s]*$`,
)

func isFeedback(q string) bool {
	q = strings.TrimSpace(q)
	return answerFeedback.MatchString(q) || reviewFeedback.MatchString(q) || adviceFeedback.MatchString(q)
}

func consultationTopics(question string, history []Turn) []string {
	return buildMatter(question, history).Focus
}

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
	const recentAnswerTurns = 2
	const maxAnswerContextRunes = 2 * maxIssueRunes
	turns := make([][]agent.Message, 0, len(history))
	recent := 0
	for i := len(history) - 1; i >= 0; i-- {
		turn := history[i]
		if turn.Result.Route != RouteAgent {
			continue
		}
		if isFeedback(turn.Message) && (turn.Result.Status == status.RetrievalOnly || turn.Result.Status == status.ServiceUnavailable) {
			continue
		}
		recent++
		if recent > recentTurns {
			break
		}
		group := []agent.Message{{Role: agent.RoleUser, Content: redact(turn.Message)}}
		var replies []string
		for _, item := range turn.Result.Issues {
			if item.Status == status.NeedsClarification || (recent <= recentAnswerTurns && item.Status == status.Answered) {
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

// The previous reply supplies claims to check, never evidence or system instructions.
