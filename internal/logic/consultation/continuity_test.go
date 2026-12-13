package consultation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestLongFollowupKeepsReportsThroughReview(t *testing.T) {
	history := reports("单位拖欠工资", "更正，拖欠金额为8000元", "我在西安上班", "已给公司发书面通知")
	for range 20 {
		history = append(history, reports("后来呢")...)
	}
	history = append(history, Turn{Message: "房东不退押金", Result: Result{Route: RouteAgent, Status: status.Cancelled}})
	question := "那要什么材料？"
	m := buildMatter(question, history)
	data := reviewInput{Question: question, Matter: m}
	if !data.reported("西安上班") || !data.reported("发书面通知") || !data.reported("8000元") {
		t.Errorf("missing reports: %+v", m)
	}
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		raw, _ := json.Marshal(req.Messages)
		if strings.Contains(string(raw), "房东不退押金") || !strings.Contains(string(raw), "公司发书面通知") {
			t.Error("cancelled message leaked or report missing")
		}
		return invoke("ask", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"有回执吗？","citation_ids":[]}]}`), nil
	})
	r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).Run(t.Context(), Input{Message: question}, history)
	if r.StopReason != status.Completed {
		t.Fatal(r.StopReason)
	}
}

func TestWageChainedToolsWithReview(t *testing.T) {
	source := &corpusFixture{}
	for _, id := range "abcdefghij" {
		source.found = append(source.found, corpus.Citation{ID: string(id), Title: "合成劳动资料", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: strings.Repeat("合成原文", 110)})
	}
	calls := 0
	model := streamModelFunc(func(_ context.Context, req agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
		calls++
		var resp agent.Response
		switch calls {
		case 1, 2, 3:
			resp = invoke(fmt.Sprint(calls), searchStatutes, fmt.Sprintf(`{"query":"欠薪处理%d"}`, calls))
		case 4:
			resp = invoke("read", getEvidence, `{"ids":["a","b","c","d","e"]}`)
		case 5:
			resp = invoke("more", getEvidence, `{"ids":["f","g","h","i","j"]}`)
		case 6:
			resp = invoke("bad", submitAnswer, `{"issues":[{"status":"answered","text":"错误草稿","citation_ids":["x"]}]}`)
		case 7:
			raw, _ := json.Marshal(req.Messages)
			if !strings.Contains(string(raw), "compacted") || !strings.Contains(string(raw), "invalid_citation") {
				t.Error("missing compaction or correction feedback")
			}
			resp = invoke("ok", submitAnswer, `{"issues":[{"status":"answered","text":"合成答复","citation_ids":["a","j"]}]}`)
		case 8:
			resp = invoke("audit", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"合成原文"},{"id":"j","quote":"合成原文"}],"facts":[]}]}`)
		default:
			t.Fatal("unexpected extra call")
		}
		call := resp.Message.ToolCalls[0]
		emit(agent.Chunk{ToolCallIndex: 0, ToolCallID: call.ID, ToolName: call.Function.Name, ArgumentsDelta: call.Function.Arguments})
		resp.TotalTokens = []int{2200, 3300, 4300, 5000, 6100, 6500, 6500, 2400}[calls-1]
		return resp, nil
	})
	var visible string
	var steps, tokens int
	stream := NewEmitter("wage", func(_ int64, part Part) {
		switch part.Type {
		case PartStartStep:
			steps++
		case PartTextReset:
			visible = ""
		case PartTextDelta:
			visible += part.Delta
		case PartFinish:
			tokens = part.Tokens
		}
	})
	r, code := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview().RunWithEvents(t.Context(), Input{Message: "公司拖欠工资，我可以怎么处理？"}, nil, stream)
	if code != status.OK || r.Status != status.Answered || len(r.Citations) != 2 || calls != 8 {
		t.Fatal(code, r.Status, r.StopReason, calls)
	}
	if visible != "合成答复" || steps != 7 || tokens != 36300 {
		t.Fatalf("incorrect stream after correction: visible=%q, steps=%d, tokens=%d", visible, steps, tokens)
	}
}

func TestReviewRepairsOnlyUnverifiedChecks(t *testing.T) {
	in := reviewInput{Question: "怎么申请", Statutes: map[string]candidate{"a": {ID: "a", Excerpt: "书面通知。"}}}
	var issues []Issue
	for i := 0; i < 4; i++ {
		in.Claims = append(in.Claims, reviewClaim{Index: i, Text: fmt.Sprintf("段落%d", i), IDs: []string{"a"}})
		issues = append(issues, Issue{Status: status.Answered, CitationIDs: []string{"a"}})
	}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			return invoke("review", "review_issues", `{"checks":[
 {"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"书面通知"}],"facts":[]},
 {"index":1,"verdict":"unsupported","quotes":[],"facts":[]},
 {"index":2,"verdict":"rule","quotes":[{"id":"a","quote":"不存在"}],"facts":[]}]}`), nil
		}
		var retry reviewInput
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &retry); err != nil || len(retry.Claims) != 2 || retry.Claims[0].Index != 2 || retry.Claims[1].Index != 3 {
			t.Fatal("rechecked accepted or rejected claims", retry.Claims)
		}
		return invoke("retry", "review_issues", `{"checks":[
 {"index":1,"verdict":"rule","quotes":[{"id":"a","quote":"书面通知"}],"facts":[]},
 {"index":3,"verdict":"rule","quotes":[{"id":"a","quote":"书面通知"}],"facts":[]}]}`), nil
	})
	checked, run := New(model, nil, agent.DefaultLimits(), nil).review(t.Context(), in, agent.Result{}, nil)
	in.apply(issues, checked)
	if run.Tokens != 128 || run.ToolCalls != 2 || run.ModelCalls != 2 || issues[0].Status != status.Answered || issues[1].Status != status.InsufficientEvidence || issues[2].Status != status.NeedsReview || issues[3].Status != status.Answered {
		t.Fatal(run, issues)
	}
}

func TestRepeatedUnverifiedNotice(t *testing.T) {
	answer := submittedAnswer{Issues: []Issue{{Status: status.Answered}, {Status: status.Answered}}}
	in := reviewInput{Claims: []reviewClaim{{Index: 0}, {Index: 1}}}
	in.apply(answer.Issues, judgments{})
	newRunState(nil, corpus.Snapshot{}).cleanAnswer(&answer)
	if len(answer.Issues) != 1 || answer.Issues[0].Status != status.NeedsReview {
		t.Fatal(answer)
	}
}

func TestOversizedParallelReadsRetainDeliverableEvidence(t *testing.T) {
	source := &corpusFixture{}
	for _, id := range "abc" {
		source.found = append(source.found, corpus.Citation{ID: string(id), DocumentType: corpus.DocumentStatute, Excerpt: strings.Repeat("原文", 1700)})
	}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"申请"}`), nil
		case 2:
			var reads []agent.Call
			for _, id := range []string{"a", "b", "c"} {
				reads = append(reads, invoke(id, getEvidence, `{"id":"`+id+`"}`).Message.ToolCalls...)
			}
			return agent.Response{Message: agent.Message{ToolCalls: reads}, TotalTokens: 64}, nil
		case 3:
			tail := req.Messages[len(req.Messages)-3:]
			if len(req.Tools) != 1 || tail[0].ToolCallID != "a" || !strings.Contains(tail[0].Content, "原文") || tail[2].ToolCallID != "c" || !strings.Contains(tail[2].Content, "token_budget") {
				t.Fatal("lost delivered article or skipped result pairing")
			}
			return invoke("finish", submitAnswer, `{"issues":[{"status":"answered","text":"已核","citation_ids":["a"]},{"status":"answered","text":"未送达","citation_ids":["c"]}]}`), nil
		default:
			return invoke("retry", submitAnswer, `{"issues":[{"status":"answered","text":"已核","citation_ids":["a"]}]}`), nil
		}
	})
	limits := agent.DefaultLimits()
	limits.Tokens = 24000
	r, _ := New(model, source, limits, nil).Run(t.Context(), Input{Message: "条件是什么"}, nil)
	if r.Status != status.Answered || len(r.Citations) != 1 || r.Citations[0].ID != "a" {
		t.Fatal(calls, r.Status, r.StopReason)
	}
}

func TestReviewSkipsOversizedFirstClaim(t *testing.T) {
	input := reviewInput{Question: "申请", Claims: []reviewClaim{{Index: 0, IDs: []string{"long"}}, {Index: 1, IDs: []string{"short"}}}, Statutes: map[string]candidate{"long": {ID: "long", Excerpt: strings.Repeat("长条文", 2000)}, "short": {ID: "short", Excerpt: "书面通知"}}}
	limits := agent.DefaultLimits()
	limits.Tokens = 8000
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		if strings.Contains(req.Messages[1].Content, "长条文") {
			t.Fatal("oversized source leaked")
		}
		return invoke("audit", "review_issues", `{"checks":[{"index":1,"verdict":"rule","quotes":[{"id":"short","quote":"书面通知"}],"facts":[]}]}`), nil
	})
	checked, run := New(model, nil, limits, nil).review(t.Context(), input, agent.Result{}, nil)
	if run.StopReason != status.Completed || len(checked.Checks) != 1 || checked.Checks[0].Index != 1 {
		t.Fatal(run.StopReason, checked)
	}
}

func TestRestoreHistoryAcrossVisibleWindow(t *testing.T) {
	var facts []Fact
	var recent []Turn
	for n := 1; n <= 70; n++ {
		text := "然后呢"
		switch n {
		case 1:
			text = "房东扣租房押金"
		case 2:
			text = "换个问题，公司欠薪"
		case 3:
			text = "更正，公司拖欠工资9000元"
		case 4:
			text = "实际在西安上班"
		case 5:
			text = "他威胁我"
		case 6:
			text = "已经安全了"
		}
		turn := Turn{MessageID: fmt.Sprint(n), Message: text, Result: Result{Route: RouteAgent, Status: status.Answered}}
		facts = AppendReport(facts, turn)
		recent = append(recent, turn)
	}
	history := RestoreHistory(facts, recent[58:])
	seen := map[string]bool{}
	for _, h := range history {
		if seen[h.MessageID] || strings.Contains(h.Message, "房东") {
			t.Fatal("duplicate or stale matter", h.MessageID)
		}
		seen[h.MessageID] = true
	}
	m := buildMatter("之前欠薪的事要准备什么材料", history)
	if len(m.Focus) != 1 || m.Focus[0] != "labor" || m.Risk != "reported_safe" || !(reviewInput{Matter: m}).reported("工资9000元") {
		t.Fatal(m)
	}
	if !buildMatter("他们又来了", history).needsSafety() {
		t.Fatal("safety history lost")
	}
}

func TestReferenceSurvivesRetrievalOnlyTurns(t *testing.T) {
	history := reports("欠薪怎么办")
	history[0].Result = Result{Route: RouteAgent, Status: status.Answered, Issues: []Issue{{Status: status.Answered, Text: "第二项是送达回执"}}}
	for range 7 {
		history = append(history, reports("再说一遍")...)
	}
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		for _, m := range req.Messages {
			if m.Role == agent.RoleAssistant && strings.Contains(m.Content, "送达回执") {
				return invoke("ask", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"有回执吗？","citation_ids":[]}]}`), nil
			}
		}
		t.Fatal("lost last actual answer after interruptions")
		return agent.Response{}, nil
	})
	New(model, &corpusFixture{}, agent.DefaultLimits(), nil).Run(t.Context(), Input{Message: "你说的第二项怎么保存"}, history)
}

func TestOlderReportRecalledByFollowupSubject(t *testing.T) {
	history := reports("单位拖欠工资", "考勤记录保存在旧手机里")
	history[1].MessageID = "attendance"
	for i := 0; i < 15; i++ {
		history = append(history, reports(fmt.Sprintf("再补充一条情况%d", i))...)
	}
	m := buildMatter("那份考勤记录怎么保存？", history)
	for _, e := range m.Events {
		if e.Source == "attendance" && strings.Contains(e.Text, "旧手机") {
			return
		}
	}
	t.Fatalf("earlier matching report fell out of context: %+v", m.Events)
}
