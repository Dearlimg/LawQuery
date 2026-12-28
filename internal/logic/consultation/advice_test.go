package consultation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestWageFormatThenCitationAndMixedClaim(t *testing.T) {
	// A malformed envelope, then an unread citation and a mixed claim. Both
	// findings must reach the author before its single substantive revision.
	source := &corpusFixture{found: []corpus.Citation{
		{ID: "a", DocumentType: corpus.DocumentStatute, Excerpt: "可以向劳动行政部门投诉。"},
		{ID: "b", DocumentType: corpus.DocumentStatute, Excerpt: "不愿调解的，可以申请仲裁。"},
	}}
	const action = "按月列出应发、实发和差额，附上对应的工资条和银行流水。"
	const draft = `{"issues":[
		{"issue_id":"ask","status":"answered","text":"无效引用的断言","citation_ids":["x"]},
		{"issue_id":"file","status":"answered","text":"申请仲裁必胜。","citation_ids":["b"]},
		{"issue_id":"act","status":"guidance","text":"` + action + `","citation_ids":[]}]}`
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		last := req.Messages[len(req.Messages)-1]
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"拖欠工资"}`), nil
		case 2:
			return invoke("bad", submitAnswer, `{"issues":[{"text":"漏状态","citation_ids":[]}]}`), nil
		case 3:
			if last.ToolCallID != "bad" || !strings.Contains(last.Content, "status") {
				t.Fatalf("missing field feedback: %s", last.Content)
			}
			return invoke("draft", submitAnswer, draft), nil
		case 4:
			if req.Tools[0].Name != "review_issues" || strings.Contains(last.Content, "无效引用") {
				t.Fatal("expected isolated review of valid siblings")
			}
			return invoke("check", "review_issues", `{"checks":[
				{"index":1,"verdict":"mixed","reason":"去掉胜诉保证，补足条件","quotes":[],"facts":[]},
				{"index":2,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		case 5:
			for _, want := range []string{"issues[0].citation_ids", "去掉胜诉保证", "act", "accepted"} {
				if last.ToolCallID != "draft" || !strings.Contains(last.Content, want) {
					t.Fatalf("missing combined feedback: %s", last.Content)
				}
			}
			return invoke("fix", submitAnswer, `{"issues":[
				{"issue_id":"act","status":"guidance","text":"`+action+`"},
				{"issue_id":"ask","status":"answered","text":"可以向劳动行政部门投诉。","citation_ids":["a"]},
				{"issue_id":"file","status":"answered","text":"不愿调解的，可以申请仲裁。","citation_ids":["b"]}]}`), nil
		case 6:
			return invoke("verify", "review_issues", `{"whole":"passed","checks":[
				{"index":0,"verdict":"question","quotes":[],"facts":[]},
				{"index":1,"verdict":"rule","quotes":[{"id":"a","quote":"劳动行政部门投诉"}],"facts":[]},
				{"index":2,"verdict":"rule","quotes":[{"id":"b","quote":"不愿调解的，可以申请仲裁"}],"proof":["b","b"],"facts":[]}]}`), nil
		}
		t.Fatal("extra submission")
		return agent.Response{}, nil
	})
	var visible string
	var tokens int
	stream := NewEmitter("wages", func(_ int64, part Part) {
		switch part.Type {
		case PartTextDelta:
			visible += part.Delta
		case PartFinish:
			tokens = part.Tokens
		}
	})
	svc := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview()
	r, code := svc.RunWithEvents(t.Context(), Input{Message: "公司拖欠工资，我可以怎么处理？"}, nil, stream)
	if code != status.OK || r.StopReason != status.Completed || len(r.Citations) != 2 || tokens != 6*64 {
		t.Fatal(code, r, tokens)
	}
	if visible != action+"可以向劳动行政部门投诉。不愿调解的，可以申请仲裁。" || r.Issues[0].CitationIDs == nil {
		t.Fatal(visible, r.Issues)
	}
}

func TestPartialAdvicePrecedesOneOmission(t *testing.T) {
	source := &corpusFixture{}
	const action = "把交接照片按日期归档，请房东逐项列出扣款金额和凭据。"
	const draft = `{"issues":[
		{"status":"answered","text":"无依据断言","citation_ids":["x"]},
		{"status":"answered","text":"保证胜诉","citation_ids":["source-1"]},
		{"status":"guidance","text":"` + action + `","citation_ids":[]},
		{"status":"needs_clarification","text":"有签字的交接单吗？","citation_ids":[]}]}`
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"押金"}`), nil
		case 2:
			return invoke("submit", submitAnswer, draft), nil
		case 3:
			return invoke("check", "review_issues", `{"checks":[
				{"index":1,"verdict":"unsupported","quotes":[],"facts":[]},
				{"index":2,"verdict":"question","quotes":[],"facts":[]},
				{"index":3,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		}
		t.Fatal("exceeded budget")
		return agent.Response{}, nil
	})
	limits := agent.DefaultLimits()
	limits.ModelCalls = 3
	var logs strings.Builder
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	svc := New(model, source, limits, logger).WithApplicabilityReview()
	r, _ := svc.Run(t.Context(), Input{Message: "房东扣押金怎么办？"}, nil)
	if r.Status != status.Guidance || r.StopReason == status.Completed || len(r.Issues) != 3 {
		t.Fatal(r)
	}
	if r.Issues[0].Text != action || r.Issues[1].Text != "有签字的交接单吗？" || len(r.Citations) != 0 {
		t.Fatal(r)
	}
	last := r.Issues[2]
	if last.Status != status.InsufficientEvidence || !strings.Contains(last.Text, "2") || includes(last.Text, "胜诉", "断言") {
		t.Fatal(last)
	}
	if !strings.Contains(logs.String(), `"guidance_count":1`) || !strings.Contains(logs.String(), `"withheld_count":2`) ||
		includes(logs.String(), action, "保证胜诉", "无依据断言") {
		t.Fatal("audit must count reviewed advice and omissions without logging drafts")
	}
}

func TestStatuteReviewDoesNotOfferCaseVerdict(t *testing.T) {
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		var tool schema
		if err := json.Unmarshal(req.Tools[0].Parameters, &tool); err != nil {
			t.Fatal(err)
		}
		checks := tool["properties"].(map[string]any)["checks"].(map[string]any)
		props := checks["items"].(map[string]any)["properties"].(map[string]any)
		for _, verdict := range props["verdict"].(map[string]any)["enum"].([]any) {
			if verdict == "reference" {
				t.Error("reviewer offered a case/web-only verdict for a statute")
			}
		}
		return invoke("review", "review_issues", `{"checks":[
			{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"可以申请"}],"facts":[]}]}`), nil
	})
	data := reviewInput{
		Claims:   []reviewClaim{{Index: 0, Text: "可以申请。", IDs: []string{"a"}}},
		Statutes: map[string]candidate{"a": {ID: "a", Excerpt: "可以申请。"}},
	}
	svc := New(model, nil, agent.DefaultLimits(), nil)
	checked, _ := svc.review(t.Context(), data, agent.Result{}, nil)
	if len(checked.Checks) != 1 || !data.supported(data.Claims[0], checked.Checks[0]) {
		t.Fatal(checked)
	}
}

func TestGuidanceWithStatuteRequiresLegalReview(t *testing.T) {
	const answer = `{"issues":[
		{"status":"guidance","text":"整理双方确认的记录。"},
		{"status":"guidance","text":"可以申请调解。","citation_ids":["a"]}]}`
	source := &corpusFixture{found: []corpus.Citation{
		{ID: "a", DocumentType: corpus.DocumentStatute, Excerpt: "可以申请调解。"},
	}}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"调解"}`), nil
		case 2:
			return invoke("d", submitAnswer, answer), nil
		case 3:
			if req.Tools[0].Name != "review_issues" {
				t.Fatal("rejected the whole draft instead of checking the cited statute")
			}
			var batch reviewInput
			if err := json.Unmarshal([]byte(req.Messages[1].Content), &batch); err != nil {
				t.Fatal(err)
			}
			if len(batch.Claims) != 2 || !batch.Claims[0].Question || batch.Claims[1].Question || batch.Claims[1].Reference {
				t.Fatal("expected independent advice and a legal claim", batch.Claims)
			}
			return invoke("check", "review_issues", `{"whole":"passed","checks":[
				{"index":0,"verdict":"question","quotes":[],"facts":[]},
				{"index":1,"verdict":"rule","quotes":[{"id":"a","quote":"可以申请调解"}],"facts":[]}]}`), nil
		}
		t.Fatal("extra call")
		return agent.Response{}, nil
	})
	svc := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview()
	r, _ := svc.Run(t.Context(), Input{Message: "纠纷如何处理？"}, nil)
	if r.StopReason != status.Completed || len(r.Citations) != 1 || r.Issues[1].Status != status.Answered {
		t.Fatal(r)
	}
}

func TestDegradedRevisionKeepsReviewedAdvice(t *testing.T) {
	const action = "把每次交货的签收单和相应付款记录放在一起。"
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("d", submitAnswer, `{"issues":[
				{"status":"guidance","text":"`+action+`"},
				{"status":"guidance","text":"肯定获赔。"}]}`), nil
		case 2:
			return invoke("v", "review_issues", `{"checks":[
				{"index":0,"verdict":"question","quotes":[],"facts":[]},
				{"index":1,"verdict":"unsupported","quotes":[],"facts":[]}]}`), nil
		case 3:
			return invoke("fix", submitAnswer, `{"issues":[
				{"status":"guidance","text":"明天一定到账。"},
				{"status":"guidance","text":"肯定获赔。"}]}`), nil
		case 4:
			return invoke("v2", "review_issues", `{"checks":[
				{"index":0,"verdict":"unsupported","quotes":[],"facts":[]}]}`), nil
		}
		t.Fatal("more than one revision")
		return agent.Response{}, nil
	})
	svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview()
	r, _ := svc.Run(t.Context(), Input{Message: "货款被拖欠，怎么办？"}, nil)
	if r.StopReason != status.TerminalRejected || r.Status != status.Guidance || r.Issues[0].Text != action {
		t.Fatal(r)
	}
}

func TestEmptyGapCannotFinishAdviceRequest(t *testing.T) {
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		if req.Tools[0].Name == "review_issues" {
			return invoke("check", "review_issues", `{"checks":[
				{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role == agent.RoleUser {
			return invoke("empty", submitAnswer, `{"issues":[{"status":"insufficient_evidence","text":"","gap":"law"}]}`), nil
		}
		if last.ToolCallID != "empty" || !strings.Contains(last.Content, "guidance") {
			t.Fatalf("no direction on how to help without legal sources: %s", last.Content)
		}
		return invoke("action", submitAnswer, `{"issues":[
			{"status":"guidance","text":"请对方把每笔扣费的时间、金额和依据发给你，逐条与账单核对。"}]}`), nil
	})
	svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview()
	r, _ := svc.Run(t.Context(), Input{Message: "收费对不上怎么办？"}, nil)
	if r.Status != status.Guidance || len(r.Citations) != 0 || !strings.Contains(r.Issues[0].Text, "账单") {
		t.Fatal(r)
	}
}

func TestEmptySearchRoundsLeaveRoomForAdvice(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{}}
	var rounds int
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		if req.Tools[0].Name == "review_issues" {
			return invoke("check", "review_issues", `{"checks":[
				{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		}
		for _, tool := range req.Tools {
			if tool.Name == searchStatutes || tool.Name == lookupStatute {
				rounds++
				batch := invoke("search", searchStatutes, fmt.Sprintf(`{"query":"证据%d"}`, rounds))
				lookup := invoke("other", lookupStatute, `{"name":"示例法","article":"5"}`)
				batch.Message.ToolCalls = append(batch.Message.ToolCalls, lookup.Message.ToolCalls...)
				return batch, nil
			}
		}
		if !strings.Contains(req.Messages[0].Content, "guidance") || rounds > 4 {
			t.Fatalf("waited until the last model/tool call after %d empty rounds", rounds)
		}
		return invoke("submit", submitAnswer, `{"issues":[
			{"status":"guidance","text":"请房东逐项写明扣款金额，和交接记录一起核对。"}]}`), nil
	})
	svc := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview()
	r, _ := svc.Run(t.Context(), Input{Message: "房东不退押金，怎么办？"}, nil)
	if r.StopReason != status.Completed || r.Status != status.Guidance || rounds < 2 || len(r.Citations) != 0 {
		t.Fatal(rounds, r)
	}
}

func TestMixedAdviceGetsActionableRevisionEvenWithoutReason(t *testing.T) {
	const action = "把每笔交付的签收单和未付款项列成表。"
	var calls int
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("draft", submitAnswer, `{"issues":[
				{"status":"guidance","text":"`+action+`这样就一定能获赔。"}]}`), nil
		case 2:
			return invoke("check", "review_issues", `{"checks":[
				{"index":0,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
		case 3:
			last := req.Messages[len(req.Messages)-1]
			var report verification
			if err := json.Unmarshal([]byte(last.Content), &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Findings) != 1 || !strings.Contains(report.Findings[0].Reason, "guidance") {
				t.Fatal("no per-issue instruction to preserve practical advice", report)
			}
			return invoke("fix", submitAnswer, `{"issues":[{"status":"guidance","text":"`+action+`"}]}`), nil
		case 4:
			return invoke("check2", "review_issues", `{"checks":[
				{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		}
		t.Fatal("extra round")
		return agent.Response{}, nil
	})
	svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview()
	r, _ := svc.Run(t.Context(), Input{Message: "对方不付货款怎么办？"}, nil)
	if r.StopReason != status.Completed || r.Status != status.Guidance || r.Issues[0].Text != action {
		t.Fatal(r)
	}
}
