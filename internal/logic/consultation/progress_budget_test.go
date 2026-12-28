package consultation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/officialweb"
)

// The fixed reservation used by the baseline and the offline comparison.
const reviewReserve = 12000

func assertHint(t *testing.T, req agent.Request, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(req.Messages[0].Content, part) {
			t.Errorf("missing %q", part)
		}
	}
}

func TestSearchProgressPerDeliveredRound(t *testing.T) {
	src := &corpusFixture{found: []corpus.Citation{
		{ID: "a", DocumentType: corpus.DocumentStatute, Excerpt: "第一条原文"},
		{ID: "b", DocumentType: corpus.DocumentStatute, Excerpt: strings.Repeat("第二条原文", 70)},
	}}
	var logs strings.Builder
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1, 2, 3:
			if calls == 2 {
				assertHint(t, req, "新增法条2", "已读法条1", "未读1")
			}
			if calls == 3 {
				assertHint(t, req, "新增法条0", "已读法条0", "连续1轮无新增")
			}
			r := invoke("s", searchStatutes, fmt.Sprintf(`{"query":"私密检索词%d"}`, calls))
			r.Message.ToolCalls = append(r.Message.ToolCalls, invoke("s2", searchStatutes, `{"query":"私密检索词1"}`).Message.ToolCalls...)
			return r, nil
		case 4:
			assertHint(t, req, "连续2轮无新增", "换方向", "澄清")
			return invoke("g", getEvidence, `{"id":"b"}`), nil
		case 5:
			assertHint(t, req, "已读法条1", "未读0")
			if strings.Contains(req.Messages[0].Content, "轮无新增") {
				t.Error("fresh read did not reset stagnation")
			}
			return invoke("d", submitAnswer, pairDraft), nil
		case 6:
			return invoke("v", "review_issues", `{"whole":"passed",`+pairChecks+"}"), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	r, _ := New(model, src, agent.DefaultLimits(), slog.New(slog.NewJSONHandler(&logs, nil))).WithApplicabilityReview().Run(t.Context(), Input{Message: "测试怎么处理"}, nil)
	if r.StopReason != status.Completed || src.searches != 3 {
		t.Fatal(r.StopReason, src.searches)
	}
	for _, want := range []string{"new_statutes", "stalled_rounds", "review_estimated_tokens", "review_used_tokens", "review_batches", "remaining_ms"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing metric %s", want)
		}
	}
	if includes(logs.String(), "私密检索词", "第一条原文", "测试怎么处理", "第一项") {
		t.Fatal("sensitive log")
	}
}

type progressCorpus struct{ *corpusFixture }

func (progressCorpus) CaseCount(context.Context, corpus.Snapshot) (int, error) { return 1, nil }
func (progressCorpus) SearchCases(context.Context, corpus.Snapshot, string) ([]corpus.Citation, error) {
	return []corpus.Citation{{ID: "case1", DocumentType: corpus.DocumentCase, Excerpt: "案例材料"}}, nil
}

func TestCaseDoesNotMaskEmptyStatuteRounds(t *testing.T) {
	src := progressCorpus{&corpusFixture{found: []corpus.Citation{}}}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("c", searchCases, `{"query":"争议"}`), nil
		case 2, 3, 4:
			if calls == 2 {
				assertHint(t, req, "案例1", "已读案例0")
			}
			return invoke("s", searchStatutes, fmt.Sprintf(`{"query":"合成%d"}`, calls)), nil
		case 5:
			for _, d := range req.Tools {
				if d.Name == searchStatutes || d.Name == lookupStatute {
					t.Error("case kept empty statute searches enabled")
				}
			}
			return invoke("read", getEvidence, `{"id":"case1"}`), nil
		case 6:
			assertHint(t, req, "已读案例1")
			return invoke("d", submitAnswer, pairDraft), nil
		case 7:
			return invoke("v", "review_issues", `{"whole":"passed",`+pairChecks+"}"), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	r, _ := New(model, src, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "查询案例"}, nil)
	if r.StopReason != status.Completed {
		t.Fatal(r)
	}
}

func TestWebReadingProgressDeduplicatesPages(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", "web_search", `{"query":"政策","source":"court"}`), nil
		case 2, 3:
			if calls == 2 {
				assertHint(t, req, "网页1", "网页正文0")
			} else {
				assertHint(t, req, "网页正文1")
			}
			return invoke("r", openPage, `{"id":"w1"}`), nil
		case 4:
			assertHint(t, req, "网页正文0", "连续1轮无新增")
			return invoke("d", submitAnswer, pairDraft), nil
		case 5:
			return invoke("v", "review_issues", `{"whole":"passed",`+pairChecks+"}"), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview().WithWeb(fakeWeb{hits: []officialweb.Reference{{Title: "官网", URL: "https://www.court.gov.cn/example"}}})
	r, _ := svc.Run(t.Context(), Input{Message: "网页测试"}, nil)
	if r.StopReason != status.Completed {
		t.Fatal(calls, r)
	}
}

func reviewHold(t *testing.T, req agent.Request) agent.Reserve {
	t.Helper()
	match := regexp.MustCompile(`复核预留(\d+)/(\d+)/(\d+)`).FindStringSubmatch(req.Messages[0].Content)
	if len(match) != 4 {
		t.Fatal("missing review allowance")
	}
	m, _ := strconv.Atoi(match[1])
	n, _ := strconv.Atoi(match[2])
	tok, _ := strconv.Atoi(match[3])
	return agent.Reserve{ModelCalls: m, ToolCalls: n, Tokens: tok}
}

func TestDynamicReserveTracksReadAndReleasesPreview(t *testing.T) {
	src := &corpusFixture{}
	for _, id := range []string{"a", "b"} {
		src.found = append(src.found, corpus.Citation{ID: id, DocumentType: corpus.DocumentStatute, Excerpt: strings.Repeat("文", 1100)})
	}
	limits := agent.DefaultLimits()
	limits.Tokens = 128000
	limits.MaxOutput = 2048
	const draft = `{"issues":[{"status":"answered","text":"合成结论","citation_ids":["a","b"]}]}`
	calls := 0
	var base, large agent.Reserve
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			assertHint(t, req, "可探索", "剩余时间")
			base = reviewHold(t, req)
			if base.Tokens >= 12000 || base.Tokens <= 0 {
				t.Fatal("small turn overreserved", base)
			}
			return invoke("s", searchStatutes, `{"query":"合成依据"}`), nil
		case 2:
			if got := reviewHold(t, req); got != base {
				t.Fatal("previews counted as full text", base, got)
			}
			return invoke("g", getEvidence, `{"ids":["a","b"]}`), nil
		case 3:
			large = reviewHold(t, req)
			if large.Tokens <= 12000 {
				t.Fatal("long evidence needs more than old reserve", large)
			}
			return invoke("pre", "review_answer", draft), nil
		case 4:
			if large.Tokens < agent.EstimateRequest(req) {
				t.Error("did not cover actual single review", large, agent.EstimateRequest(req))
			}
			return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"文文"},{"id":"b","quote":"文文"}],"facts":[]}]}`), nil
		case 5:
			if got := reviewHold(t, req); got != (agent.Reserve{}) {
				t.Fatal("preview approval should release hold", got)
			}
			return invoke("final", submitAnswer, draft), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	r, _ := New(model, src, limits, nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "测试"}, nil)
	if calls != 5 || r.StopReason != status.Completed {
		t.Fatal(calls, r)
	}
}

// Same model and tool policy in both arms. The model keeps exploring until
// it must submit. A two-batch verifier needs both calls left at that point.
func TestTwoReviewBatchesVersusFixedReserve(t *testing.T) {
	for _, dynamic := range []bool{false, true} {
		t.Run(fmt.Sprint(dynamic), func(t *testing.T) {
			limits := agent.DefaultLimits()
			limits.ModelCalls = 5
			limits.MaxOutput = reviewTokensPerCitation
			src := &corpusFixture{found: []corpus.Citation{
				{ID: "a", DocumentType: corpus.DocumentStatute, Excerpt: "第一条原文"},
				{ID: "b", DocumentType: corpus.DocumentStatute, Excerpt: "第二条原文"},
			}}
			searches, reviews := 0, 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				if req.Tools[0].Name == "review_issues" {
					var in reviewInput
					if err := json.Unmarshal([]byte(req.Messages[1].Content), &in); err != nil || len(in.Claims) != 1 {
						t.Fatal("expected one claim")
					}
					reviews++
					c := in.Claims[0]
					return invoke("v", "review_issues", fmt.Sprintf(`{"whole":"passed","checks":[{"index":%d,"verdict":"rule","quotes":[{"id":"%s","quote":"条原文"}],"facts":[]}]}`, c.Index, c.IDs[0])), nil
				}
				if len(req.Tools) > 1 {
					searches++
					return invoke("s", searchStatutes, fmt.Sprintf(`{"query":"合成%d"}`, searches)), nil
				}
				return invoke("d", submitAnswer, `{"issues":[{"status":"answered","text":"问一","citation_ids":["a"]},{"status":"answered","text":"问二","citation_ids":["b"]}]}`), nil
			})
			state := newRunState(src, corpus.Snapshot{ID: "fixture"})
			state.question = "两个问题"
			state.audit = &validationAudit{}
			f := &answerFeedback{service: New(model, src, limits, nil), state: state, denied: map[string]judgment{}}
			state.feedback = f
			tools := state.tools()
			h := &turnHooks{}
			b := h.useBudget(tools, limits)
			b.feedback = f
			b.progress.attach(tools)
			runner, err := agent.New(h.wrap(model), tools, limits)
			if err != nil {
				t.Fatal(err)
			}
			turn := modelTurn(state.question, nil, nil, nil)
			turn.Reserve = h.reserve
			if !dynamic {
				turn.Reserve = func() agent.Reserve {
					return agent.Reserve{ModelCalls: 1, ToolCalls: 1, Tokens: reviewReserve + reviewHintBytes}
				}
			}
			r := runner.RunTurn(t.Context(), turn, h.observe, nil)
			t.Logf("searches=%d reviews=%d calls=%d stop=%s", searches, reviews, r.ModelCalls, r.StopReason)
			if len(state.read) != 2 || !state.read["a"] || !state.read["b"] {
				t.Fatal("lost a key source", state.read)
			}
			if r.ModelCalls != 5 || r.ToolCalls != 5 || r.Tokens != 320 {
				t.Fatal("accounting", r)
			}
			if dynamic {
				if r.StopReason != status.Completed || reviews != 2 || searches != 2 {
					t.Fatal(r)
				}
			} else if reviews != 1 || r.StopReason == status.Completed {
				t.Fatal("fixed baseline", r)
			}
		})
	}
}

func TestReviewEstimateMatchesPackingWithoutMutation(t *testing.T) {
	limits := agent.DefaultLimits()
	limits.MaxOutput = reviewTokensPerCitation
	in := reviewInput{Question: "合成问题", ParagraphCount: 3, Reviewed: map[int]string{0: "已核查"},
		Claims: []reviewClaim{{Index: 1, Question: true, Text: "步骤一"}, {Index: 2, Question: true, Text: "步骤二"}}}
	before, _ := json.Marshal(in)
	plan := in.estimate(limits)
	after, _ := json.Marshal(in)
	if string(before) != string(after) {
		t.Fatal("forecast edited input")
	}
	cost := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		cost += agent.EstimateRequest(req)
		var batch reviewInput
		if json.Unmarshal([]byte(req.Messages[1].Content), &batch) != nil || len(batch.Claims) != 1 {
			t.Fatal("batch")
		}
		return invoke("v", "review_issues", fmt.Sprintf(`{"whole":"passed","checks":[{"index":%d,"verdict":"question","quotes":[],"facts":[]}]}`, batch.Claims[0].Index)), nil
	})
	_, usage := New(model, nil, limits, nil).review(t.Context(), in, agent.Result{}, nil)
	if plan.ModelCalls != 2 || plan.ToolCalls != 2 || plan.Tokens != cost || usage.Tokens != 128 {
		t.Fatal(plan, cost, usage)
	}
}

func TestProgressWaitsForActualDelivery(t *testing.T) {
	state := newRunState(&corpusFixture{}, corpus.Snapshot{ID: "snap"})
	tools := state.tools()
	var p retrievalProgress
	p.attach(tools)
	tool := tools[0]
	raw, err := tool.Run(t.Context(), json.RawMessage(`{"query":"读取"}`))
	if err != nil || len(p.pending) != 1 {
		t.Fatal(err)
	}
	p.advance(nil) // runner skipped an otherwise valid result
	if len(p.read) != 0 || p.lastHint != "" || p.statuteHit || len(state.read) != 0 || len(p.pending) != 0 {
		t.Fatal("undelivered evidence changed progress")
	}
	tool.OnSuccess(raw)
	p.advance(nil)
	hint := p.lastHint
	p.advance(nil) // stream fallback, same round
	if !strings.Contains(hint, "已读法条1") || hint != p.lastHint || p.statuteRounds != 1 || !state.read["source-1"] {
		t.Fatal(p)
	}
}

func TestBudgetFeedbackBoundedAndTerminalOnly(t *testing.T) {
	limits := agent.DefaultLimits()
	state := newRunState(&corpusFixture{}, corpus.Snapshot{})
	f := &answerFeedback{service: New(nil, nil, limits, nil), state: state, reviewed: 6, accepted: 3}
	b := turnBudget{left: agent.Reserve{ModelCalls: 20, ToolCalls: 32, Tokens: 128000}, feedback: f}
	b.progress = retrievalProgress{stalled: 20, searched: true, statuteRounds: 4, unread: 200}
	hold := b.reserve()
	req := agent.Request{Messages: []agent.Message{{Role: agent.RoleSystem, Content: "base"}}, Tools: []agent.Definition{{Name: submitAnswer}}}
	out := b.beforeModel(req)
	assertHint(t, out, "可探索约0/0/0", "仅可提交", "最近复核通过3项，待修正3项")
	if includes(out.Messages[0].Content, "换方向", "探索额度紧张") {
		t.Fatal("terminal request still encourages exploration")
	}
	if req.Messages[0].Content != "base" || agent.EstimateRequest(out)-agent.EstimateRequest(req) > hold.Tokens-b.held.Tokens {
		t.Fatal("unreserved feedback bytes", out.Messages, hold)
	}
	b.left.ModelCalls = 3
	req.Tools = append(req.Tools, agent.Definition{Name: searchCases})
	next := b.beforeModel(req)
	assertHint(t, next, "探索额度紧张")
	if agent.EstimateRequest(next)-agent.EstimateRequest(req) > reviewHintBytes {
		t.Fatal("oversized hint")
	}
}

func TestReviewUsageIncludesWholeCheck(t *testing.T) {
	var logs strings.Builder
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("d", submitAnswer, pairDraft), nil
		case 2:
			return invoke("v", "review_issues", `{`+pairChecks+"}"), nil
		case 3:
			return invoke("w", "review_draft", `{"whole":"passed"}`), nil
		}
		t.Fatal("unexpected call")
		return agent.Response{}, nil
	})
	r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), slog.New(slog.NewJSONHandler(&logs, nil))).WithApplicabilityReview().Run(t.Context(), Input{Message: "测试问题"}, nil)
	if r.StopReason != status.Completed || !strings.Contains(logs.String(), `"review_used_tokens":128`) || !strings.Contains(logs.String(), `"review_batches":2`) {
		t.Fatal("supplemental verification missing from usage")
	}
}

func TestTightBudgetPreservesFirstRequest(t *testing.T) {
	limits := agent.DefaultLimits()
	first := 0
	for _, narrow := range []bool{false, true} {
		if narrow {
			limits.Tokens = first + reviewHintBytes
		}
		calls := 0
		model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
			calls++
			if calls == 1 {
				first = agent.EstimateRequest(req)
				if first > limits.Tokens {
					t.Fatalf("request cost %d > %d", first, limits.Tokens)
				}
				return invoke("d", submitAnswer, pairDraft), nil
			}
			return invoke("v", "review_issues", `{"whole":"passed",`+pairChecks+"}"), nil
		})
		r, _ := New(model, &corpusFixture{}, limits, nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "合成问题"}, nil)
		if calls != 2 || r.StopReason != status.Completed {
			t.Fatalf("narrow=%t calls=%d limit=%d stop=%s", narrow, calls, limits.Tokens, r.StopReason)
		}
	}
}

func TestTightBudgetPreservesPendingEvidence(t *testing.T) {
	limits := agent.DefaultLimits()
	state := newRunState(&corpusFixture{}, corpus.Snapshot{})
	f := &answerFeedback{service: New(nil, nil, limits, nil), state: state}
	b := turnBudget{left: agent.Reserve{ModelCalls: 6, ToolCalls: 8, Tokens: 24000}, feedback: f, submitCost: 14000}
	raw, _ := json.Marshal(candidate{ID: "a", DocumentType: corpus.DocumentStatute, Excerpt: strings.Repeat("文", 2400)})
	tools := []agent.Tool{{Definition: agent.Definition{Name: getEvidence}, Run: func(context.Context, json.RawMessage) (json.RawMessage, error) { return raw, nil }}}
	b.progress.attach(tools)
	_, _ = tools[0].Run(t.Context(), nil)
	hold := b.reserve()
	if hold.Tokens+b.submitCost+len(raw) > b.left.Tokens {
		t.Fatal("review reserve crowds out the evidence it needs", hold)
	}
	b.progress.advance(nil)
	if b.reserve().Tokens <= hold.Tokens {
		t.Fatal("pending costs outlived their round")
	}
}

func TestRevisionUsesDraftBatchesAndWholeFeedback(t *testing.T) {
	limits := agent.DefaultLimits()
	limits.ModelCalls, limits.MaxOutput = 6, reviewTokensPerCitation
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			assertHint(t, req, "复核预留1/1/")
			return invoke("d", submitAnswer, pairDraft), nil
		case 4:
			assertHint(t, req, "复核预留2/2/", "最近复核通过2项", "整稿需修正", "仅可提交")
			return invoke("r", submitAnswer, strings.Replace(pairDraft, "第二项", "修订项", 1)), nil
		case 2, 5:
			return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		case 3, 6:
			whole := "failed"
			if calls == 6 {
				whole = "passed"
			}
			return invoke("v", "review_issues", fmt.Sprintf(`{"whole":"%s","checks":[{"index":1,"verdict":"question","quotes":[],"facts":[]}]}`, whole)), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	r, _ := New(model, &corpusFixture{}, limits, nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "合成问题"}, nil)
	if r.StopReason != status.Completed || calls != 6 {
		t.Fatal(calls, r)
	}
}

func TestBudgetHintIgnoresClockJitter(t *testing.T) {
	if remainingTimeHint(44983*time.Millisecond) != remainingTimeHint(44999*time.Millisecond) {
		t.Fatal("clock jitter changed the initial system prompt")
	}
	for _, limit := range []time.Duration{5 * time.Second, 15 * time.Second} {
		if remainingTimeHint(limit) == remainingTimeHint(limit+time.Millisecond) {
			t.Errorf("missing threshold at %s", limit)
		}
	}
}
