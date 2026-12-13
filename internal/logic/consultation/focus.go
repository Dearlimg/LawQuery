package consultation

import (
	"regexp"
	"slices"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/status"
)

var (
	feeIntent   = regexp.MustCompile("出钱|费用|交费|花钱|要钱|收费|免费|多少钱|律师费|缴费")
	timeIntent  = regexp.MustCompile("打官司多久|多长时间|多久|审限|几个月|多少天|起诉期限|多长时[间日]")
	placeIntent = regexp.MustCompile("找谁|找哪|哪个部门|哪个机构|去哪|去哪里|联系哪|管辖|电话|具体地址|怎么办理")
)

func isFollowup(q string) bool {
	if materialFollowup.MatchString(q) {
		return true
	}
	if len([]rune(q)) > 32 {
		return false
	}
	return feeIntent.MatchString(q) || timeIntent.MatchString(q) || placeIntent.MatchString(q)
}

func (s *runState) focus() string {
	if !slices.Contains(s.topics, "labor") {
		return ""
	}
	switch {
	case placeIntent.MatchString(s.question):
		return "管辖"
	case feeIntent.MatchString(s.question):
		return "费用"
	case timeIntent.MatchString(s.question):
		return "期限"
	}
	return ""
}

var gapLabels = map[string]string{
	"other_costs":    "复印、邮寄等支出的承担方式",
	"inspection_fee": "劳动监察投诉是否收费", "court_fee": "法院收费标准", "legal_aid": "律师费用或法律援助条件",
	"materials": "申请材料及证件要求", "trial_time": "法院审理期限", "duration": "实际结案或到账时间",
	"location": "当地受理机构、地址或电话", "procedure": "程序适用条件", "law": "本争点适用的具体规定",
}

func (s *runState) missing(key string) string {
	if key == "materials" && materialFollowup.MatchString(s.question) && includes(s.question, "证件", "身份证", "复印件") {
		return "具体要出示哪些证件、是否要带原件或复印件以及份数，请向办理窗口确认。"
	}
	label := gapLabels[key]
	if key == "" || key == "law" {
		switch s.focus() {
		case "费用":
			label = "各项办理费用"
		case "期限":
			label = "办理期限"
			if s.processingTime() {
				label = gapLabels["duration"]
			}
		case "管辖":
			label = gapLabels["location"]
		default:
			if materialFollowup.MatchString(s.question) {
				label = gapLabels["materials"]
			}
		}
	}
	if label == "" {
		label = gapLabels["law"]
	}
	return "关于" + label + "，现有审核资料不足以确认。"
}

func (s *runState) needsLocation() bool {
	return s.focus() == "管辖" && homeOnly.MatchString(s.question) && !workLocation.MatchString(s.question)
}

// A closed label prevents the model from smuggling an unsupported conclusion into a gap.
func (s *runState) clarifyLocation(a *submittedAnswer) {
	if !s.needsLocation() {
		return
	}
	for _, issue := range a.Issues {
		if issue.Status == status.NeedsClarification && workLocation.MatchString(issue.Text) {
			return
		}
	}
	prompt := Issue{Status: status.NeedsClarification, Text: "你实际在哪个市、区县上班？如果知道，也请补充用人单位所在地。", CitationIDs: []string{}}
	if len(a.Issues) < maxIssues {
		a.Issues = append(a.Issues, prompt)
	}
}

func (s *runState) citationTexts(item Issue) []string {
	var texts []string
	for _, id := range item.CitationIDs {
		doc := s.byID[id]
		if doc.DocumentType == corpus.DocumentStatute {
			texts = append(texts, doc.Excerpt)
		}
	}
	return texts
}
