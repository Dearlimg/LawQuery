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
		{topic: "family", terms: []string{"离婚", "结婚", "婚姻", "彩礼", "夫妻", "抚养权", "探望权", "抚养费", "收养关系"}},
		{topic: "inheritance", terms: []string{"遗嘱", "遗产", "继承", "遗赠"}},
		{topic: "property", terms: []string{"物权", "居住权", "抵押权", "相邻权", "业主大会", "业主共同"}},
		{topic: "personality", terms: []string{"隐私权", "个人信息", "肖像权", "名誉权", "人格权"}},
		{topic: "tort", terms: []string{"高空抛物", "侵权责任", "安全保障义务", "动物致害", "楼上掉"}},
		{topic: "civil_general", terms: []string{"诉讼时效", "民事行为能力", "监护人", "宣告失踪"}},
		{topic: "labor", terms: []string{"工资", "欠薪", "讨薪", "劳动报酬", "劳动合同",
			"劳动关系", "劳动仲裁", "劳动人事争议", "劳动争议", "劳动保障监察", "用人单位", "被辞退", "加班费",
			"劳动监察", "经济补偿金", "加付赔偿金", "薪水", "薪资", "不发薪", "拖欠工钱", "试用期", "竞业限制", "劳动者"}},
		{topic: "injury", terms: []string{"被打了", "被打伤", "被打后", "被打怎么办", "被老板打",
			"打了我", "打我", "动手打", "殴打", "挨打",
			"恐吓", "威胁人身安全", "人身威胁", "尾随", "家暴", "家庭暴力", "故意伤害", "人身伤害", "人身损害", "伤情", "验伤", "治安处罚", "治安管理处罚"}},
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
