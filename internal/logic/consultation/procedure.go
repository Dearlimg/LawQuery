package consultation

import (
	"encoding/json"
	"regexp"
	"slices"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/status"
)

const mediationLaw = "中华人民共和国劳动争议调解仲裁法"

var generalWageQuestion = regexp.MustCompile(`^(?:我|我们)?(?:公司|单位|老板|用人单位)?(?:拖欠(?:了)?(?:我|我们)?(?:的)?工资|欠薪)[，,。？?\s]*(?:我|我们)?(?:可以|应该|该|能)?(?:怎么办|怎么处理|如何处理|怎么维权|如何维权)[啊呢？?。！!\s]*$`)

func (s *runState) wageOverview() bool {
	return slices.Equal(s.topics, []string{"labor"}) && generalWageQuestion.MatchString(s.question)
}

func (s *runState) proceduralHint() string {
	if s.wageOverview() {
		return "用户只问欠薪处理途径。优先一次检索劳动争议调解仲裁法有关投诉和仲裁的规定，已有相关 excerpt 后直接提交。分别用一句话说明向谁投诉、什么条件下可申请仲裁，保留不愿调解的选项。不要比较快慢或成本，不展开其他程序、材料、赔偿、时效，不追问地址。"
	}
	if materialFollowup.MatchString(s.question) {
		return "结合上次答复中的办理途径，分别检索各途径的申请材料。只答上轮最主要的两种办理途径，不新增途径。优先说明用户所问的那一类材料。若问证件，先点明原文明确要求填写的证件号码类型，再说提交的文书。区分填写号码和出示实物，省略无关表格字段。主张需要递交某文书时，必须引用明确规定递交义务的原文，不能只引列举文书内容的条文。保留口头办理等适用例外。不推断免交义务。无法核实的具体材料要求另列一个 materials 缺口。"
	}
	switch s.focus() {
	case "费用":
		return "按途径拆分费用。先答劳动仲裁收费依据，另列监察投诉及法院费用。"
	case "期限":
		if s.processingTime() {
			return "用户问从受理到结案要多久。先核对仲裁审理期限及延长条件，再查法院审限。不要复述费用、申请时效、起诉期限。"
		}
	case "管辖":
		return "分别核对劳动监察和劳动仲裁的地域管辖，结论必须各自 answered 并引用。追问工作地单独用 needs_clarification，只写疑问句。"
	}
	return ""
}

func (s *runState) processingTime() bool {
	return s.focus() == "期限" && includes(s.question, "打官司", "仲裁", "审理", "结案", "维权") &&
		!includes(s.question, "多长时间内", "多久前", "时效", "起诉期限", "离职后", "试用", "多久内", "最迟", "仲裁申请", "申请仲裁")
}

// Pin short procedural rules in the search result itself to conserve calls.
// The read flag is set only after the agent accepted the complete tool payload.
func (s *runState) anchor(doc corpus.Citation) bool {
	if !slices.Equal(s.topics, []string{"labor"}) || doc.DocumentType != corpus.DocumentStatute {
		return false
	}
	if doc.Title == "劳动保障监察条例" && doc.Article == "13" {
		return s.focus() == "管辖"
	}
	if doc.Title != mediationLaw {
		return false
	}
	switch s.focus() {
	case "管辖":
		return doc.Article == "21"
	case "费用":
		return doc.Article == "53" && !includes(s.question, "只问", "律师费", "诉讼费", "支付令")
	case "期限":
		return s.processingTime() && doc.Article == "43"
	default:
		return (doc.Article == "9" || doc.Article == "5") && includes(s.question, "拖欠工资", "欠薪") && includes(s.question, "怎么办", "怎么处理", "如何处理", "怎么维权")
	}
}

func (s *runState) markExcerpts(raw json.RawMessage) {
	var hits []candidate
	if json.Unmarshal(raw, &hits) != nil {
		return
	}
	for _, h := range hits {
		if h.Excerpt != "" && h.Excerpt == s.byID[h.ID].Excerpt {
			s.read[h.ID] = true
		}
	}
}

func (s *runState) staleIssue(item Issue) bool {
	if item.Status == status.InsufficientEvidence && !feeIntent.MatchString(s.question) &&
		!charge.MatchString(s.question) && !includes(s.question, "法律援助", "律师", "复印", "邮寄", "交通费") {
		for _, gap := range []string{"inspection_fee", "other_costs", "court_fee", "legal_aid"} {
			if item.Text == s.missing(gap) {
				return true
			}
		}
	}
	if (s.rephrasing || includes(s.question, "欠薪", "拖欠工资")) && item.Status == status.InsufficientEvidence {
		if item.Text == s.missing("location") && !placeIntent.MatchString(s.question) && !includes(s.question, "地址", "联系", "哪里") {
			return true
		}
	}
	if len(s.topics) > 1 {
		return false
	}
	if s.focus() == "" && includes(s.question, "拖欠工资", "欠薪") && !charge.MatchString(s.question) && item.Status == status.InsufficientEvidence && charge.MatchString(item.Text) {
		return true
	}
	if s.focus() == "费用" && !materialFollowup.MatchString(s.question) && item.Status == status.Answered {
		if !includes(s.question, "材料", "流程", "怎么申请") && includes(item.Text, "补正", "申请书副本", "提交申请书") {
			return true
		}
	}
	if !s.processingTime() && s.focus() != "管辖" {
		return false
	}
	if feeIntent.MatchString(s.question) {
		return false
	}
	if charge.MatchString(item.Text) {
		return true
	}
	return s.processingTime() && includes(item.Text, "仲裁时效", "申请时效", "申请仲裁的时效")
}
