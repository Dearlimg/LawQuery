package corpus

import (
	"slices"
	"strings"
)

// SearchTopics recognizes explicit topics supported by the reviewed corpus.
// Empty means no routing hint. An explicit hint never falls back across topics.
func SearchTopics(text string) []string {
	topics := []string{}
	for _, entry := range []struct {
		topic string
		terms []string
	}{
		{topic: "labor", terms: []string{"工资", "欠薪", "讨薪", "劳动报酬", "劳动合同",
			"劳动关系", "劳动仲裁", "劳动人事争议", "劳动争议", "劳动保障监察", "用人单位", "被辞退", "加班费",
			"劳动监察", "经济补偿金", "加付赔偿金", "薪水", "薪资", "不发薪", "拖欠工钱"}},
		{topic: "injury", terms: []string{"被打了", "被打伤", "被打后", "被打怎么办", "被老板打",
			"打了我", "打我", "动手打", "殴打", "挨打",
			"故意伤害", "人身伤害", "人身损害", "伤情", "验伤", "治安处罚", "治安管理处罚"}},
		{topic: "rental", terms: []string{"租房", "租赁", "房东", "租客", "出租人", "承租人", "退租", "房租"}},
	} {
		if slices.ContainsFunc(entry.terms, func(term string) bool { return strings.Contains(text, term) }) {
			topics = append(topics, entry.topic)
		}
	}
	if len(topics) == 0 && strings.Contains(text, "合同") {
		return []string{"contract"}
	}
	return topics
}
