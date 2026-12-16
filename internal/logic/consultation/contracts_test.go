package consultation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"LawQuery/internal/config"
	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/officialweb"
)

func TestToolContracts(t *testing.T) {
	s := newRunState(&catalogFixture{}, corpus.Snapshot{})
	s.signedIn = true
	s.mathFacts = map[string]calculationFact{"a": {}, "b": {}}
	s.feedback = &answerFeedback{}
	s.web = officialweb.New("")
	var walk func(string, map[string]any)
	walk = func(path string, node map[string]any) {
		if node["type"] == "object" && node["additionalProperties"] != false {
			t.Errorf("%s open object", path)
		}
		props, _ := node["properties"].(map[string]any)
		for key, v := range props {
			child := v.(map[string]any)
			if desc, _ := child["description"].(string); strings.TrimSpace(desc) == "" {
				t.Errorf("%s.%s missing description", path, key)
			}
			walk(path+"."+key, child)
		}
		if item, ok := node["items"].(map[string]any); ok {
			walk(path+"[]", item)
		}
	}
	for _, tool := range append(s.tools(), reviewTool()) {
		var root map[string]any
		if err := json.Unmarshal(tool.Definition.Parameters, &root); err != nil {
			t.Fatal(err)
		}
		walk(tool.Definition.Name, root)
	}
}

func TestParameterCorrections(t *testing.T) {
	for _, tc := range []struct{ name, tool, args, field string }{
		{"over-limit", getEvidence, `{"ids":["1","2","3","4","5","6","7","8","9","10","11"]}`, "ids"},
		{"both", getEvidence, `{"ids":["a"],"id":"b"}`, "id"},
		{"neither", getEvidence, `{}`, "id"},
		{"empty-list", getEvidence, `{"ids":[]}`, "ids"},
		{"blank-item", getEvidence, `{"ids":[" "]}`, "ids"},
		{"duplicate", getEvidence, `{"ids":["a","a"]}`, "ids"},
		{"type", getEvidence, `{"id":345}`, "id"},
		{"array", getEvidence, `[]`, "$"},
		{"invalid-json", getEvidence, `{"ids":[]`, "$"},
		{"missing", searchStatutes, `{}`, "query"},
		{"empty", searchStatutes, `{"query":""}`, "query"},
		{"blank", searchStatutes, `{"query":"  "}`, "query"},
		{"unknown", searchStatutes, `{"query":"x","user_id":"sensitive-value"}`, "$"},
		{"extra-json", searchStatutes, `{"query":"x"}{}`, "$"},
		{"bad-date", searchStatutes, `{"query":"test","applicable_date":"2026-02-29"}`, "applicable_date"},
		{"date-pad", searchStatutes, `{"query":"test","applicable_date":"2024-2-9"}`, "applicable_date"},
		{"long", searchStatutes, `{"query":"` + strings.Repeat("字", 81) + `"}`, "query"},
		{"bad-type", searchStatutes, `{"query":null}`, "query"},
		{"region", "web_search", `{"subject":"法律援助申请","region":"sensitive-value"}`, "region"},
		{"subject", "web_search", `{"subject":"sensitive-value","region":"全国"}`, "subject"},
		{"operation", calculateValues, `{"operation":"xyz","issue_id":"a","fact_ids":["fact-x-1","fact-x-2"]}`, "operation"},
		{"facts", calculateValues, `{"operation":"sum_amounts","issue_id":"a","fact_ids":["fact-x-1"]}`, "fact_ids"},
		{"invalid-article", lookupStatute, `{"name":"示例法","article":"第〇x条"}`, "article"},
		{"long-text", submitAnswer, `{"issues":[{"text":"` + strings.Repeat("字", maxIssueRunes+1) + `","status":"answered","citation_ids":[]}]}`, "text"},
		{"guest-context", submitAnswer, `{"issues":[{"text":"x","status":"answered","citation_ids":[]}],"memory_suggestion":{}}`, "$"},
		{"empty-issues", "review_answer", `{"issues":[]}`, "issues"},
		{"bad-status", submitAnswer, `{"issues":[{"text":"x","status":"sensitive-value","citation_ids":[]}]}`, "status"},
		{"unknown-field", submitAnswer, `{"issues":[{"text":"x","status":"answered","citation_ids":[],"sensitive-value":1}]}`, "issues"},
		{"duplicate-id", submitAnswer, `{"issues":[{"issue_id":"p1","text":"x","status":"needs_review","citation_ids":[]},{"issue_id":"p1","text":"y","status":"needs_review","citation_ids":[]}]}`, "issue_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				if calls == 1 {
					return invoke("bad", tc.tool, tc.args), nil
				}
				if calls == 2 {
					m := req.Messages[len(req.Messages)-1]
					var got struct {
						Field, Message, Error string
						Example               json.RawMessage `json:"correct_example"`
					}
					if err := json.Unmarshal([]byte(m.Content), &got); err != nil {
						t.Fatal(err)
					}
					if m.ToolCallID != "bad" || got.Error != "invalid_arguments" || !strings.Contains(got.Field, tc.field) {
						t.Fatal(m)
					}
					if got.Message == "" || len(got.Example) == 0 || strings.Contains(m.Content, "sensitive-value") {
						t.Fatal(m)
					}
					return invoke("ok", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"请补充事实","citation_ids":[]}]}`), nil
				}
				return invoke("r", "review_issues", `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
			})
			source := &corpusFixture{}
			svc := New(model, source, agent.DefaultLimits(), nil).WithWeb(officialweb.New("")).WithApplicabilityReview()
			r, _ := svc.Run(t.Context(), Input{Message: "10元和20元"}, nil)
			if r.StopReason != status.Completed || calls != 3 || source.searches != 0 {
				t.Fatal(r.StopReason, calls, source.searches)
			}
		})
	}
}

func TestCorrectionLimitPerTurn(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		return invoke("bad", getEvidence, `{"ids":[]}`), nil
	})
	svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil)
	for i := 1; i <= 2; i++ {
		r, _ := svc.Run(t.Context(), Input{Message: "10元和20元"}, nil)
		if calls != i*3 || r.Status != status.NeedsReview || r.StopReason != "tool_correction_limit" {
			t.Fatal(calls, r)
		}
	}
}

func TestAgentSelectsExactArticle(t *testing.T) {
	source := &corpusFixture{}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			return invoke("lookup", "lookup_statute", `{"name":"测试法","article":"第十二条","applicable_date":"2024-02-29"}`), nil
		}
		return invoke("ok", submitAnswer, `{"issues":[{"status":"answered","text":"测试","citation_ids":["source-1"]}]}`), nil
	})
	r, _ := New(model, source, agent.DefaultLimits(), nil).Run(t.Context(), Input{Message: "10元和20元"}, nil)
	if source.query.StatuteName != "测试法" || source.query.Article != "第十二条" || source.query.ApplicableDate != "2024-02-29" {
		t.Fatal(source.query)
	}
	if r.Status != status.Answered || calls != 2 {
		t.Fatal(r.Status, calls)
	}
}

func TestStreamCorrectionIsPairedAndLimitedByRound(t *testing.T) {
	calls := 0
	model := streamModelFunc(func(_ context.Context, req agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
		calls++
		if calls == 1 {
			for _, tool := range req.Tools {
				if tool.Name == calculateValues {
					t.Error("no input facts")
				}
			}
			resp := invoke("first", getEvidence, `{"ids":[]}`)
			for _, id := range []string{"second", "third"} {
				resp.Message.ToolCalls = append(resp.Message.ToolCalls, invoke(id, getEvidence, `{"id":false}`).Message.ToolCalls...)
			}
			return resp, nil
		}
		tail := req.Messages[len(req.Messages)-3:]
		for i, id := range []string{"first", "second", "third"} {
			if tail[i].ToolCallID != id || !strings.Contains(tail[i].Content, "correct_example") {
				t.Fatal(tail)
			}
		}
		return invoke("submit", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"请补充。","citation_ids":[]}]}`), nil
	})
	svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil)
	r, _ := svc.RunWithEvents(t.Context(), Input{Message: "测试"}, nil, NewEmitter("test", func(int64, Part) {}))
	if calls != 2 || r.StopReason != status.Completed {
		t.Fatal(calls, r)
	}
}

func TestReviewerParameterFeedback(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			return invoke("bad", "review_issues", `{"checks":[]}`), nil
		}
		if !strings.Contains(req.Messages[1].Content, "correct_example") {
			t.Fatal(req.Messages[1])
		}
		return invoke("review", "review_issues", `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
	})
	data := reviewInput{Claims: []reviewClaim{{Index: 0, Question: true, Text: "请核对。"}}}
	checked, usage := New(model, nil, agent.DefaultLimits(), nil).review(t.Context(), data, agent.Result{}, nil)
	if len(checked.Checks) != 1 || usage.ModelCalls != 2 {
		t.Fatal(usage)
	}
}

type catalogFixture struct {
	corpusFixture
	snapshot string
	offset   int
}

func (f *catalogFixture) Catalog(ctx context.Context, s corpus.Snapshot, offset int) ([]corpus.Coverage, error) {
	f.snapshot = s.ID
	f.offset = offset
	return []corpus.Coverage{{Title: "合成规范", Articles: 7}}, nil
}

func TestAgentInspectsPinnedCatalog(t *testing.T) {
	src := &catalogFixture{}
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == agent.RoleUser {
			return invoke("index", "list_statutes", `{"offset":3}`), nil
		}
		if !strings.Contains(last.Content, "合成规范") || !strings.Contains(last.Content, "2026-12-09") {
			t.Fatal(last)
		}
		return invoke("done", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"请补充。","citation_ids":[]}]}`), nil
	})
	r, _ := New(model, src, agent.DefaultLimits(), nil).Run(t.Context(), Input{Message: "目录"}, nil)
	if src.snapshot != "snapshot" || src.offset != 3 || len(r.Citations) != 0 || src.searches != 0 {
		t.Fatal(src, r)
	}
}

func TestCorrectionReturnsMatchingFieldAndResetsAfterSuccess(t *testing.T) {
	src := &corpusFixture{}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1, 2, 4, 5:
			return invoke("bad", searchStatutes, `{}`), nil
		case 3, 6:
			m := req.Messages[len(req.Messages)-1]
			var c correction
			if json.Unmarshal([]byte(m.Content), &c) != nil || c.Field != "$.query" {
				t.Fatal(m)
			}
			return invoke("fixed", searchStatutes, fmt.Sprintf(`{"query":"测试%d"}`, calls)), nil
		default:
			return invoke("done", submitAnswer, `{"issues":[{"status":"answered","text":"测试","citation_ids":["source-1"]}]}`), nil
		}
	})
	r, _ := New(model, src, agent.DefaultLimits(), nil).Run(t.Context(), Input{Message: "测试"}, nil)
	if r.StopReason != status.Completed || src.searches != 2 {
		t.Fatal(r, src)
	}
}

func TestConsultationBudgetSupportsLateEvidence(t *testing.T) {
	for _, name := range []string{"AGENT_MAX_MODEL_CALLS", "AGENT_MAX_TOOL_CALLS", "AGENT_MAX_TOTAL_TOKENS", "AGENT_MAX_OUTPUT_TOKENS"} {
		t.Setenv(name, "")
	}
	limits, err := config.LoadAgentLimits()
	if err != nil {
		t.Fatal(err)
	}
	src := &corpusFixture{}
	for n := range 10 {
		src.found = append(src.found, corpus.Citation{
			ID: fmt.Sprint(n), Title: "合成规范", Article: fmt.Sprint(n + 1), DocumentType: corpus.DocumentStatute,
			Excerpt: strings.Repeat("合成原文", 50),
		})
	}
	counts := []int{3695, 3806, 4651, 5179, 4839, 4785, 4092}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if calls <= len(counts) {
			if len(req.Tools) == 1 {
				t.Fatal("forced early submission", calls)
			}
			r := invoke("s", searchStatutes, fmt.Sprintf(`{"query":"查证%d"}`, calls))
			r.TotalTokens = counts[calls-1]
			return r, nil
		}
		switch calls {
		case 8:
			return invoke("read", getEvidence, `{"ids":["4","5"]}`), nil
		case 9:
			return invoke("done", submitAnswer, `{"issues":[{"status":"answered","text":"合成结果","citation_ids":["4"]}]}`), nil
		default:
			return invoke("verify", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"4","quote":"合成原文"}],"facts":[]}]}`), nil
		}
	})
	svc := New(model, src, limits, nil).WithApplicabilityReview()
	r, _ := svc.Run(t.Context(), Input{Message: "测试"}, reports("前情", "追问"))
	if calls != 10 || r.Status != status.Answered || src.searches != 7 {
		t.Fatal(calls, r.Status, src.searches)
	}
}

func TestFallbackDoesNotCountCandidatesAsCitations(t *testing.T) {
	var log strings.Builder
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		if req.Messages[len(req.Messages)-1].Role == agent.RoleUser {
			return invoke("s", searchStatutes, `{"query":"检索"}`), nil
		}
		return agent.Response{}, nil
	})
	svc := New(model, &corpusFixture{}, agent.DefaultLimits(), slog.New(slog.NewJSONHandler(&log, nil)))
	r, _ := svc.Run(t.Context(), Input{Message: "测试"}, nil)
	if r.Status != status.RetrievalOnly || !strings.Contains(log.String(), `"citation_count":0`) || !strings.Contains(log.String(), `"candidate_count":1`) {
		t.Fatal(r.Status, log.String())
	}
}

func TestAllCitationErrorsReportedWithoutInventedIDs(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			return invoke("bad", submitAnswer, `{"issues":[{"status":"answered","text":"A","citation_ids":["fabricated"]},{"status":"answered","text":"B","citation_ids":[]}]}`), nil
		}
		if calls == 2 {
			feedback := req.Messages[len(req.Messages)-1].Content
			if !strings.Contains(feedback, "issues[0].citation_ids[0]") || !strings.Contains(feedback, "issues[1].citation_ids") || strings.Contains(feedback, "fabricated") {
				t.Fatal(feedback)
			}
			return invoke("correct", submitAnswer, `{"issues":[{"status":"guidance","text":"整理时间线。","citation_ids":[]},{"status":"needs_clarification","text":"是否已办理？","citation_ids":[]}]}`), nil
		}
		if req.Tools[0].Name != "review_issues" {
			t.Fatal("not reviewed")
		}
		return invoke("check", "review_issues", `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]},{"index":1,"verdict":"question","quotes":[],"facts":[]}]}`), nil
	})
	svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview()
	r, _ := svc.Run(t.Context(), Input{Message: "怎么整理"}, nil)
	if r.StopReason != status.Completed || r.Issues[0].Status != "guidance" || len(r.Citations) != 0 {
		t.Fatal(r)
	}
}

func TestGuidanceCannotBypassReview(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			return invoke("bad", submitAnswer, `{"issues":[{"status":"guidance","text":"虚构的法律结论","citation_ids":[]}]}`), nil
		}
		if calls == 2 {
			if req.Tools[0].Name != "review_issues" || !strings.Contains(req.Messages[len(req.Messages)-1].Content, `"uncited":true`) {
				t.Fatal("not independently checked as uncited")
			}
			return invoke("reject", "review_issues", `{"checks":[{"index":0,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
		}
		return agent.Response{}, nil
	})
	r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "测试"}, nil)
	if r.Status != "insufficient_evidence" || strings.Contains(r.Issues[0].Text, "虚构") {
		t.Fatal(r)
	}
}

func TestMixedBatchCannotResetCorrectionLimit(t *testing.T) {
	stopped := false
	h := newCorrectionHooks(nil, func() { stopped = true })
	for i := 0; i <= maxCorrections; i++ {
		h.observe(agent.Event{Kind: agent.EventModel, Code: status.OK})
		h.observe(agent.Event{Kind: agent.EventTool, Tool: searchStatutes, Code: status.OK})
		h.observe(agent.Event{Kind: agent.EventTool, Tool: searchStatutes, Code: status.InvalidArguments})
	}
	if !stopped {
		t.Fatal("a valid sibling call masked repeated failures")
	}
}

func TestReviewReusesOnlyUnchangedCitedParagraph(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		var batch reviewInput
		if err := json.Unmarshal([]byte(req.Messages[len(req.Messages)-1].Content), &batch); err != nil {
			t.Fatal(err)
		}
		if calls == 2 && (len(batch.Claims) != 1 || batch.Claims[0].Index != 1) {
			t.Error("reviewed unchanged law again")
		}
		if calls == 2 && batch.Reviewed[0] != "第一版" {
			t.Error("reviewer lost the unchanged paragraph when assessing the revised answer")
		}
		if calls == 3 && len(batch.Claims) != 2 {
			t.Error("changed law skipped")
		}
		return invoke("check", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"核验"}],"facts":[]},{"index":1,"verdict":"question","quotes":[],"facts":[]}]}`), nil
	})
	s := newRunState(&corpusFixture{}, corpus.Snapshot{})
	s.audit = &validationAudit{runID: "test"}
	f := answerFeedback{state: s, service: New(model, s.source, agent.DefaultLimits(), nil), denied: map[string]judgment{}}
	in := reviewInput{Claims: []reviewClaim{{Index: 0, Text: "第一版", IDs: []string{"a"}}, {Index: 1, Text: "建议", Question: true}}, Statutes: map[string]candidate{"a": {Excerpt: "核验文本"}}}
	for _, text := range []string{"第一版", "第一版", "第二版"} {
		in.Claims[0].Text = text
		js, r := f.verify(t.Context(), in, agent.Result{})
		if r.StopReason != status.Completed || len(js.Checks) != 2 {
			t.Fatal(js, r)
		}
	}
	if calls != 3 {
		t.Fatal(calls)
	}
}

func TestBudgetHookIncludesVerifierAndLastCall(t *testing.T) {
	tools := []agent.Tool{{Check: func(context.Context, json.RawMessage, agent.Result) agent.ToolCheck {
		return agent.ToolCheck{Usage: agent.Result{ModelCalls: 2, ToolCalls: 2, Tokens: 400}}
	}}}
	var h turnHooks
	h.useBudget(tools, agent.Limits{ModelCalls: 8, ToolCalls: 10, Tokens: 20000})
	h.observe(agent.Event{Kind: agent.EventModel, Tokens: 500})
	tools[0].Check(t.Context(), nil, agent.Result{})
	h.observe(agent.Event{Kind: agent.EventTool})
	r := agent.Request{Messages: []agent.Message{{Role: agent.RoleSystem, Content: "base"}}, Tools: []agent.Definition{{Name: submitAnswer}}}
	out := h.beforeModel(r)
	msg := out.Messages[0].Content
	if !strings.Contains(msg, "5/7/19100") || !strings.Contains(msg, "仅可提交") || r.Messages[0].Content != "base" || h.reserve().Tokens < agent.EstimateRequest(out)-agent.EstimateRequest(r) {
		t.Fatal(msg)
	}
}

func TestWebLimitIsNotAParameterFailure(t *testing.T) {
	s := newRunState(&corpusFixture{}, corpus.Snapshot{})
	s.webCalls = maxWebCalls
	data, err := s.webSearch(t.Context(), json.RawMessage(`{"subject":"法律援助申请","region":"全国"}`))
	if err != nil || !strings.Contains(string(data), "unavailable") || s.webCalls != maxWebCalls {
		t.Fatal(string(data), err)
	}
}
