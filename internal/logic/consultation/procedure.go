package consultation

import (
	"encoding/json"
	"slices"
	"strings"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/status"
)

const mediationLaw = "中华人民共和国劳动争议调解仲裁法"

func (s *runState) proceduralHint() string {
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
	if s.rephrasing && item.Status == status.InsufficientEvidence {
		if item.Text == s.missing("location") && !placeIntent.MatchString(s.question) && !includes(s.question, "地址", "联系", "哪里") {
			return true
		}
		if item.Text == s.missing("inspection_fee") && !feeIntent.MatchString(s.question) && !charge.MatchString(s.question) {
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

func (s *runState) restoreRules(a *submittedAnswer) {
	// Use verbatim text only when the model omitted a directly applicable rule.
	// No generated paraphrases, dates or telephone numbers are introduced.
	for _, id := range s.order {
		doc := s.byID[id]
		if !s.read[id] || !s.anchor(doc) {
			continue
		}
		if slices.ContainsFunc(a.Issues, func(i Issue) bool { return slices.Contains(i.CitationIDs, id) }) {
			continue
		}
		if len(a.Issues) >= maxIssues {
			break
		}
		excerpt := strings.TrimSpace(doc.Excerpt)
		if !validText(excerpt, maxIssueRunes) {
			continue
		}
		rule := Issue{Status: status.Answered, Text: excerpt, CitationIDs: []string{id}}
		a.Issues = append([]Issue{rule}, a.Issues...)
	}
}
