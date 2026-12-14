package workspace

import (
	"strconv"
	"testing"

	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
)

func TestConversationSummarySurvivesWindow(t *testing.T) {
	var summary []consultation.Fact
	add := func(id, text string, code status.Code) {
		summary = consultation.AppendReport(summary, consultation.Turn{MessageID: id, Message: text, Result: consultation.Result{Route: consultation.RouteAgent, Status: code}})
	}
	add("1", "公司拖欠工资", status.Answered)
	add("2", "实际在西安上班", status.Answered)
	add("3", "更正，金额为8000元", status.Answered)
	add("4", "对方威胁我", status.RetrievalOnly)
	add("5", "我已经安全了", status.Answered)
	for i := 6; i <= 100; i++ {
		add(strconv.Itoa(i), "然后呢", status.Answered)
	}
	add("101", "换个问题，房东扣押金", status.Cancelled)
	seen := map[string]string{}
	for _, f := range summary {
		seen[f.MessageID] = f.Text
	}
	if len(summary) > 32 || seen["1"] != "公司拖欠工资" || seen["2"] == "" || seen["3"] == "" || seen["4"] == "" || seen["5"] == "" || seen["100"] == "" || seen["101"] != "" {
		t.Fatalf("lost origin, correction, location or safety history: %v", seen)
	}
	add("102", "换个问题，房东扣押金", status.Answered)
	if summary[len(summary)-1].MessageID != "102" || summary[0].MessageID != "1" {
		t.Fatalf("lost source history on switch: %v", summary)
	}
}
