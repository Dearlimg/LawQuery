package consultation

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"LawQuery/internal/status"
)

var (
	charge         = regexp.MustCompile("收费|免费|收取|交费|出钱|缴费|费用|付费|交纳|缴纳|受理费|申请费|花钱")
	contact        = regexp.MustCompile("123[0-9]{2}|[0-9]{7,}|[0-9]{3,4}-[0-9]+|具体地址为|联系电话是")
	parallel       = regexp.MustCompile("可.{0,10}(并行|同时进行|同时使用|同时申请)")
	estimate       = regexp.MustCompile("(通常|平均|一般|大概|左右|大约|约需).{0,15}(个月|半月|天|周)|(个月|半月|天|周).{0,4}左右")
	numericTerm    = regexp.MustCompile("[0-9零一二三四五六七八九十百两]+(?:个?月|天|日|年|周|元|倍|%)")
	articleMention = regexp.MustCompile("第[0-9一二三四五六七八九十百千零]+条(?:之[0-9一二三四五六七八九十百千零]+)?")
	splitClaims    = regexp.MustCompile("[。！？；;\\n]+")
)

func includes(text string, words ...string) bool {
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(text, w) })
}

func supports(texts []string, terms ...string) bool {
	return slices.ContainsFunc(texts, func(text string) bool {
		for _, term := range terms {
			if !strings.Contains(text, term) {
				return false
			}
		}
		return true
	})
}

func canonicalQuantity(value string) string {
	value = strings.NewReplacer("天", "日", "个月", "月", "两", "二").Replace(value)
	number := strings.TrimRight(value, "年月日周元倍%")
	n, err := strconv.Atoi(number)
	if n == 100 {
		return "一百" + value[len(number):]
	}
	if err != nil || n <= 0 || n > 99 {
		return value
	}
	digits := []rune("零一二三四五六七八九")
	var out string
	if n >= 20 {
		out = string(digits[n/10])
	}
	if n >= 10 {
		out += "十"
	}
	if n%10 > 0 {
		out += string(digits[n%10])
	}
	return out + value[len(number):]
}

var percent = regexp.MustCompile("百分之([一二三四五六七八九十百零]+)")

func quantities(text string) map[string]bool {
	text = percent.ReplaceAllString(text, "${1}%")
	result := map[string]bool{}
	for _, term := range numericTerm.FindAllString(text, -1) {
		result[canonicalQuantity(term)] = true
	}
	return result
}

// Legacy use only, for callers without semantic review. Check claims within the current issue only. These guards cover known failure
// modes; they do not purport to decide semantic entailment for arbitrary prose.
func (s *runState) unsupported(item Issue) string {
	texts := s.citationTexts(item)
	for _, article := range articleMention.FindAllString(item.Text, -1) {
		if !slices.ContainsFunc(item.CitationIDs, func(id string) bool {
			c := s.byID[id]
			return c.Article != "" && c.MatchesArticle(article)
		}) {
			return "law"
		}
	}
	if s.staleIssue(item) {
		return "unrelated"
	}
	// A following sentence can refer to the order without naming it again.
	if gap := paymentOrderGap(item.Text, texts); gap != "" {
		return gap
	}
	for _, claim := range splitClaims.Split(item.Text, -1) {
		if claim == "" {
			continue
		}
		if gap := claimGap(claim, texts); gap != "" {
			return gap
		}
	}
	return ""
}

func unsupportedInspectionPlace(claim string, texts []string) bool {
	if !includes(claim, "监察", "劳动行政", "劳动部门") {
		return false
	}
	for _, place := range []string{"公司所在地", "用人单位所在地", "注册地", "用工所在地", "工作地"} {
		if strings.Contains(claim, place) && !supports(texts, "监察", place) {
			return true
		}
	}
	return false
}

func paymentOrderGap(text string, texts []string) string {
	if !strings.Contains(text, "支付令") {
		return ""
	}
	if !supports(texts, "支付令") {
		return "procedure"
	}
	for _, term := range []string{"生效", "异议", "强制执行"} {
		if strings.Contains(text, term) && !supports(texts, "支付令", term) {
			return "procedure"
		}
	}
	return ""
}

func claimGap(claim string, texts []string) string {
	switch {
	case unsupportedInspectionPlace(claim, texts):
		return "location"
	case includes(claim, "投诉") && includes(claim, "劳动行政", "劳动监察", "劳动保障监察") &&
		!supports(texts, "投诉"):
		return "procedure"
	case includes(claim, "复印件") && !supports(texts, "复印件"):
		return "materials"
	case includes(claim, "身份证原件") && !supports(texts, "身份证原件"):
		return "materials"
	case includes(claim, "复印费", "邮寄费", "交通费", "自行支出") && !supports(texts, "费用承担"):
		return "other_costs"
	case contact.MatchString(claim):
		return "location"
	case parallel.MatchString(claim):
		return "procedure"
	case includes(claim, "律师费") && !supports(texts, "律师费"):
		return "legal_aid"
	case includes(claim, "法律援助") && !supports(texts, "法律援助"):
		return "legal_aid"

	case estimate.MatchString(claim) && includes(claim, "仲裁", "结案", "拿到", "耗时", "一审", "打官司"):
		return "duration"
	case strings.Contains(strings.ReplaceAll(claim, "非终局裁决", ""), "终局裁决") && includes(claim, "逾期生效", "逾期裁决生效"):
		return "procedure"
	case includes(claim, "一审", "简易程序", "普通程序") && !supports(texts, "审结"):
		return "trial_time"
	}
	if charge.MatchString(claim) {
		if includes(claim, "投诉", "监察") && !supports(texts, "投诉", "收费") {
			return "inspection_fee"
		}
		if includes(claim, "支付令", "诉讼费", "法院", "起诉") && !supports(texts, "交纳", "费") {
			return "court_fee"
		}
		if includes(claim, "仲裁") && !supports(texts, "仲裁", "不收费") {
			return "law"
		}
		if includes(claim, "仲裁") && includes(claim, "需要收费", "要交费", "要收费") && !includes(claim, "不需要", "不要") {
			return "law"
		}
	}
	if includes(claim, "仲裁") && includes(claim, "管辖", "履行地", "用人单位所在地", "用工所在地") {
		if !supports(texts, "劳动合同履行地", "用人单位所在地") {
			return "location"
		}
		if strings.Contains(claim, "用工所在地或劳动合同履行地") {
			return "location"
		}
	}
	evidence := quantities(strings.Join(texts, "\n"))
	for term := range quantities(claim) {
		if !evidence[term] {
			return "law"
		}
	}
	return ""
}

func (s *runState) cleanAnswer(a *submittedAnswer) {
	seen := map[string]bool{}
	overviewAnswered := s.wageOverview() && slices.ContainsFunc(a.Issues, func(i Issue) bool {
		return i.Status == status.Answered
	})
	kept := a.Issues[:0]
	for _, issue := range a.Issues {
		if !s.semanticReview && s.staleIssue(issue) {
			continue
		}
		if s.needsLocation() && issue.Status == status.NeedsClarification {
			continue
		}
		if issue.Status == status.InsufficientEvidence || issue.Status == status.NeedsReview {
			if overviewAnswered && (issue.Text == unsupportedNotice ||
				issue.Text == uncheckedNotice || issue.Text == s.missing("law")) {
				continue
			}
			key := string(issue.Status) + "/" + issue.Topic + "/" + issue.Text
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		kept = append(kept, issue)
	}
	a.Issues = kept
	if slices.Contains(s.topics, "injury") {
		slices.SortStableFunc(a.Issues, func(left, right Issue) int {
			if left.Topic == right.Topic {
				return 0
			}
			if left.Topic == "injury" {
				return -1
			}
			if right.Topic == "injury" {
				return 1
			}
			return 0
		})
	}
	s.clarifyLocation(a)
	if len(a.Issues) == 0 {
		a.Issues = []Issue{{Status: status.InsufficientEvidence, Text: s.missing("law"), CitationIDs: []string{}}}
	}
}
