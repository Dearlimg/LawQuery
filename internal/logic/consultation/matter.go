package consultation

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

const (
	recentTurns        = 6
	maxEventRunes      = 180
	maxEvents          = 5
	maxRolesPerReport  = 4
	shortFollowupRunes = 32
)

// Rebuild only from this conversation. Neither assistant drafts nor retrieved
// documents establish events. A correction supersedes earlier assertions.
type matterState struct {
	Background []string      `json:"background_topics,omitempty"`
	Focus      []string      `json:"current_topics,omitempty"`
	Events     []matterEvent `json:"user_reports,omitempty"`
	Pending    string        `json:"last_question_to_user,omitempty"`
	Risk       string        `json:"safety,omitempty"`
	start      int
}

type matterEvent struct {
	Roles      []string `json:"roles,omitempty"`
	Source     string   `json:"message_id,omitempty"`
	Text       string   `json:"text"`
	Correction bool     `json:"correction,omitempty"`
}

var (
	actorRole    = regexp.MustCompile(`用人单位|劳动者|出租人|承租人|房东|租客|夫妻|老板|雇主|前夫|前妻|债权人|债务人|对方当事人|物业公司`)
	newMatter    = regexp.MustCompile(`^(?:另外问|换个|换一个|另一个|新问题|另一件|不说这个|与前面无关|跟之前无关|重新开始|忘掉之前)`)
	correction   = regexp.MustCompile(`更正|纠正|说错|记错|写错|搞错|改口|不是.{1,32}[，, ]?而?是`)
	continuation = regexp.MustCompile(`^(?:那|还|然后|现在|刚才|后来|接下来|如果|对方|他们|她们|他|她|这个|这种|这事|又|已经|我刚|我又|我和|我跟|我私下|我已经|上面|之前|刚刚|所以|但是|可是|能否|需要|怎么办|可以吗|具体|没有|有的|是的|第二|第一)`)
	danger       = regexp.MustCompile(`恐吓|人身威胁|威胁.{0,8}(?:伤害|打|杀|人身|安全|家人)|威胁我|要弄死|要杀|扬言.{0,8}(?:打|杀|伤害)|跟踪我|尾随|堵(?:在)?(?:我|家门|门口)|家暴|殴打|挨打|被.{0,6}打(?:了|伤|过|后|怎么办)|打了我|打我|动手打|限制.{0,5}人身自由|不让我走|强行闯入|持刀|掐脖子`)
	escalation   = regexp.MustCompile(`(?:他们|她们|他|她|对方|那个人|这些人|又).{0,6}(?:来了|找上门|跟着我|到(?:我家|门口|楼下)|在(?:门口|楼下|外面)|闯进|堵我)|(?:门口|楼下).{0,4}有人`)
	dangerNow    = regexp.MustCompile(`正在|现在就|就在|来了|到了|在门口|在楼下|跟着我|不让我走|冲进|闯进|还在|又来|就在外面`)
	safeNow      = regexp.MustCompile(`(?:我|已经|目前|现在|暂时|确认)(?:已经|暂时|目前|现在|很)?安全(?:了|[，。！,!\s]|$)|脱离危险|危险解除|已无危险|没有人身危险`)
	benignThreat = regexp.MustCompile(`威胁我.{0,3}(?:起诉|打官司|扣工资|辞退|解雇|报警|不退|涨租|开除|投诉|举报)|(?:不会|没有|没被|并未|并没有)(?:被)?(?:威胁|打我|打了我|殴打|跟踪)`)
)

func shortReport(message string) string {
	text := []rune(redact(message))
	if len(text) > maxEventRunes {
		return string(text[:maxEventRunes/2]) + "…" + string(text[len(text)-maxEventRunes/2:])
	}
	return string(text)
}

func (m *matterState) updateRisk(text string) bool {
	active := false
	for _, clause := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("，。；！,;!\n", r) }) {
		if m.needsSafety() && safeNow.MatchString(clause) && !includes(clause, "吗", "没有脱离", "还没脱离", "不安全", "没有安全", "没有解除") {
			m.Risk = "reported_safe"
			active = false
		}
		if includes(clause, "假设", "举例", "课堂案例", "小说", "电影") {
			continue
		}
		if benignThreat.MatchString(clause) {
			clause = benignThreat.ReplaceAllString(clause, "")
			if !danger.MatchString(clause) {
				continue
			}
		}
		direct := danger.MatchString(clause) || slices.Contains(corpus.SearchTopics(clause), "injury") && !includes(clause, "治安管理处罚", "治安处罚", "人身损害")
		resumed := m.Risk != "" && escalation.MatchString(clause)
		if direct || resumed {
			m.Risk = "possible_danger"
			active = true
			if dangerNow.MatchString(clause) {
				m.Risk = "immediate"
			}
		}
	}
	return active
}

func (m matterState) needsSafety() bool {
	return m.Risk == "possible_danger" || m.Risk == "immediate"
}

func hasOtherDispute(text string) bool {
	topics := corpus.SearchTopics(actorRole.ReplaceAllString(text, ""))
	return slices.ContainsFunc(topics, func(topic string) bool { return topic != "injury" })
}

func (m *matterState) advance(text string, index int) {
	topics := corpus.SearchTopics(text)
	linked := continuation.MatchString(text) || isFollowup(text) || correction.MatchString(text)
	different := len(topics) > 0 && len(m.Background) > 0 && !slices.ContainsFunc(topics, func(t string) bool {
		return slices.Contains(m.Background, t)
	})
	if newMatter.MatchString(text) || (different && !linked && !slices.Contains(topics, "injury")) {
		*m = matterState{start: index}
	}
	active := m.updateRisk(text)

	if active && !slices.Contains(topics, "injury") {
		topics = append(topics, "injury")
	}
	for _, topic := range topics {
		if !slices.Contains(m.Background, topic) {
			m.Background = append(m.Background, topic)
		}
	}
	switch {
	case active && len(topics) > 1 && !hasOtherDispute(text):
		// An actor's role alone does not make an emergency a new tenancy or family dispute.
		m.Focus = []string{"injury"}
	case len(topics) > 0:
		m.Focus = topics
	case m.needsSafety() && linked:
		m.Focus = []string{"injury"}
	case !linked && m.Pending == "" && len([]rune(text)) > shortFollowupRunes:
		m.Focus = nil
	}
}

func buildMatter(question string, prior []Turn) matterState {
	var m matterState
	for i, turn := range prior {
		if turn.Result.Route != RouteAgent || turn.Result.Status == status.Cancelled || isFeedback(turn.Message) {
			continue
		}
		m.advance(turn.Message, i)
		m.Events = append(m.Events, matterEvent{
			Source: turn.MessageID, Text: shortReport(turn.Message), Correction: correction.MatchString(turn.Message),
			Roles: actorRole.FindAllString(turn.Message, maxRolesPerReport),
		})
		m.Pending = ""
		for _, item := range turn.Result.Issues {
			if item.Status == status.NeedsClarification {
				m.Pending = shortReport(item.Text)
			}
		}
	}
	m.advance(question, len(prior))
	if correction.MatchString(question) {
		m.Pending = ""
	}
	if len(m.Events) > maxEvents {
		// Retain the origin and latest correction even after many short follow-ups.
		tail := len(m.Events) - maxEvents + 1
		keep := []matterEvent{m.Events[0]}
		for i := len(m.Events) - 1; i > 0; i-- {
			if !m.Events[i].Correction {
				continue
			}
			if i < tail {
				keep = append(keep, m.Events[i])
				tail++
			}
			break
		}
		m.Events = append(keep, m.Events[tail:]...)
	}
	return m
}

func (m matterState) bind(turn *agent.Turn) {
	if len(m.Events) == 0 && !m.needsSafety() {
		return
	}
	raw, _ := json.Marshal(m)
	turn.Context = append(turn.Context, agent.Message{
		Role: agent.RoleUser, Content: "事项记录（按时间排列的用户自述，非证据；更正优先，待答问题不代表事实）：" + string(raw),
	})
}
