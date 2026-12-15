package consultation

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	calculateValues  = "calculate_values"
	calendarDays     = "calendar_days_between"
	sumAmounts       = "sum_amounts"
	maxMathFacts     = 16
	maxIssueIDRunes  = 64
	maxCalculations  = 4
	factMessageLabel = "本轮数字候选，需核对语义、单位和确定性："
)

var (
	civilDatePattern = regexp.MustCompile(`[0-9]{4}(?:-[0-9]{2}-[0-9]{2}|年[0-9]{1,2}月[0-9]{1,2}日)`)
	yuanPattern      = regexp.MustCompile(`[+\-＋－−]?[0-9]+(?:\.[0-9]{1,2})?[ \t]*元`)
	amountSign       = strings.NewReplacer("＋", "+", "－", "-", "−", "-")
)

type calculationFact struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Value     string `json:"value"`
	Unit      string `json:"unit"`
	Text      string `json:"text"`
	StartByte int    `json:"start_byte"`
	EndByte   int    `json:"end_byte"`
	minor     int64
}

type calculation struct {
	ID      string            `json:"id"`
	IssueID string            `json:"issue_id"`
	Value   string            `json:"value"`
	Unit    string            `json:"unit"`
	Method  string            `json:"method"`
	Source  string            `json:"source"`
	Inputs  []calculationFact `json:"inputs"`
}

func currentCalculationFacts(message string) []calculationFact {
	facts := []calculationFact{}
	for _, position := range civilDatePattern.FindAllStringIndex(message, -1) {
		start, end := position[0], position[1]
		if invalidNumberBoundary(message, start, end) {
			continue
		}
		text := message[start:end]
		format := time.DateOnly
		if strings.HasSuffix(text, "日") {
			format = "2006年1月2日"
		}
		date, err := time.Parse(format, text)
		if err == nil && date.Year() > 0 {
			facts = append(facts, calculationFact{
				Type: "date", Value: date.Format(time.DateOnly), Unit: "民用日期",
				Text: text, StartByte: start, EndByte: end,
			})
		}
	}
	positions := yuanPattern.FindAllStringIndex(message, -1)
	for i, position := range positions {
		start, end := position[0], position[1]
		rangeStart := i+1 < len(positions) && joinsAmounts(message, position, positions[i+1])
		rangeEnd := i > 0 && joinsAmounts(message, positions[i-1], position)
		if rangeStart || rangeEnd || invalidNumberBoundary(message, start, end) {
			continue
		}
		text := message[start:end]
		cents, err := yuanToCents(text)
		if err == nil {
			facts = append(facts, calculationFact{
				Type: "amount", Value: centsToYuan(cents), Unit: "元",
				Text: text, StartByte: start, EndByte: end, minor: cents,
			})
		}
	}
	if len(facts) > maxMathFacts {
		return nil
	}
	slices.SortFunc(facts, func(a, b calculationFact) int { return a.StartByte - b.StartByte })
	if len(facts) > 0 {
		prefix := "fact-" + rand.Text() + "-"
		for i := range facts {
			facts[i].ID = prefix + strconv.Itoa(i+1)
		}
	}
	return facts
}

func invalidNumberBoundary(message string, start, end int) bool {
	left, right := message[:start], message[end:]
	previous, _ := utf8.DecodeLastRuneInString(strings.TrimRightFunc(left, unicode.IsSpace))
	next, _ := utf8.DecodeRuneInString(right)
	insideToken := unicode.IsDigit(previous) || unicode.IsDigit(next) ||
		(previous < utf8.RuneSelf && unicode.IsLetter(previous)) || (next < utf8.RuneSelf && unicode.IsLetter(next))
	if insideToken || strings.ContainsRune(".．+-＋－−~～—–/$¥￥€£_%％", previous) ||
		strings.ContainsRune("-＋－−~～—–/_%％", next) {
		return true
	}
	if previous == ',' || previous == '，' {
		comma := strings.LastIndex(left, string(previous))
		beforeComma, _ := utf8.DecodeLastRuneInString(left[:comma])
		if unicode.IsDigit(beforeComma) {
			return true
		}
	}
	return false
}

func joinsAmounts(message string, first, second []int) bool {
	between := strings.TrimSpace(message[first[1]:second[0]])
	switch between {
	case "~", "～", "—", "–", "-":
		return true
	case "":
		sign, _ := utf8.DecodeRuneInString(message[second[0]:second[1]])
		return strings.ContainsRune("-－−", sign)
	default:
		return false
	}
}

func yuanToCents(text string) (int64, error) {
	value := amountSign.Replace(strings.TrimSpace(strings.TrimSuffix(text, "元")))
	whole, fraction, _ := strings.Cut(value, ".")
	return strconv.ParseInt(whole+fraction+strings.Repeat("0", 2-len(fraction)), 10, 64)
}

func centsToYuan(cents int64) string {
	digits := strconv.FormatInt(cents, 10)
	negative := ""
	if cents < 0 {
		negative, digits = "-", digits[1:]
	}
	if len(digits) < 3 {
		digits = strings.Repeat("0", 3-len(digits)) + digits
	}
	point := len(digits) - 2
	return negative + digits[:point] + "." + digits[point:]
}

func (s *runState) calculate(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var input struct {
		IssueID      string   `json:"issue_id"`
		ConfirmedCNY bool     `json:"confirmed_cny"`
		Operation    string   `json:"operation"`
		FactIDs      []string `json:"fact_ids"`
	}
	invalid := invalidParam("fact_ids", "fact_ids 请按顺序选择本轮不同的同类数字，日期仅选起止两个，金额不得溢出。")
	if err := json.Unmarshal(args, &input); err != nil {
		return nil, invalid
	}
	withinLimits := len(input.FactIDs) >= 2 && len(input.FactIDs) <= maxMathFacts
	if !withinLimits || !validText(input.IssueID, maxIssueIDRunes) {
		return nil, invalid
	}
	result := calculation{
		ID: "calc-" + rand.Text(), IssueID: input.IssueID, Source: "本轮用户陈述",
		Inputs: make([]calculationFact, 0, len(input.FactIDs)),
	}
	seen := make(map[string]bool, len(input.FactIDs))
	for _, id := range input.FactIDs {
		fact, found := s.mathFacts[id]
		if !found || seen[id] {
			return nil, invalid
		}
		seen[id] = true
		result.Inputs = append(result.Inputs, fact)
	}
	switch input.Operation {
	case calendarDays:
		if len(result.Inputs) != 2 || result.Inputs[0].Type != "date" || result.Inputs[1].Type != "date" {
			return nil, invalid
		}
		start, _ := time.Parse(time.DateOnly, result.Inputs[0].Value)
		end, _ := time.Parse(time.DateOnly, result.Inputs[1].Value)
		if end.Before(start) {
			return nil, invalid
		}
		// Use calendar dates at UTC midnight to avoid offsets and time.Duration saturation.
		result.Value = strconv.FormatInt((end.Unix()-start.Unix())/int64(24*time.Hour/time.Second), 10)
		result.Unit = "自然日"
		result.Method = "Asia/Shanghai 民用日期，计入起始日，结束日不计入"
	case sumAmounts:
		if !input.ConfirmedCNY {
			return nil, invalidParam("confirmed_cny", "confirmed_cny 仅在确定均为人民币时传 true。")
		}
		var sum, next big.Int
		for _, fact := range result.Inputs {
			if fact.Type != "amount" || fact.Unit != "元" {
				return nil, invalid
			}
			sum.Add(&sum, next.SetInt64(fact.minor))
		}
		if !sum.IsInt64() {
			return nil, invalid
		}
		result.Value = centsToYuan(sum.Int64())
		result.Unit = "元"
		result.Method = "人民币金额按分精确求和，保留原金额正负号"
	default:
		return nil, invalid
	}
	s.calculations[result.ID] = result
	s.describe(result.Value + " " + result.Unit)
	return json.Marshal(result)
}

func (result calculation) display() string {
	sources := make([]string, 0, len(result.Inputs))
	for _, input := range result.Inputs {
		sources = append(sources, input.Text)
	}
	return fmt.Sprintf("计算结果 %s %s。口径为%s。%s中的输入为 %s。",
		result.Value, result.Unit, result.Method, result.Source, strings.Join(sources, "、"))
}
