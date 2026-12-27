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

// A tool name remembered from a previous request must not reach its handler.
func TestHiddenSearchCannotExecute(t *testing.T) {
	src := &corpusFixture{found: []corpus.Citation{}}
	n := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		n++
		if n == 4 {
			for _, d := range req.Tools {
				if d.Name == searchStatutes {
					t.Fatal("expected hidden search")
				}
			}
		}
		if n <= 4 {
			return invoke(fmt.Sprint(n), searchStatutes, fmt.Sprintf(`{"query":"测试%d"}`, n)), nil
		}
		last := req.Messages[len(req.Messages)-1]
		if last.ToolCallID != "4" || !strings.Contains(last.Content, "hint") {
			t.Errorf("missing actionable rejection: %v", last)
		}
		return agent.Response{}, nil
	})
	New(model, src, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "测试"}, nil)
	if src.searches != 3 {
		t.Errorf("backend executed %d searches", src.searches)
	}
}

func TestHistoricalFactInMiddle(t *testing.T) {
	const fact = "我已经签收了通知"
	history := []Turn{{MessageID: "m1", Message: strings.Repeat("甲", 100) + fact + " test@example.com " + strings.Repeat("乙", 100), Result: Result{Route: RouteAgent, Status: status.Guidance, Issues: []Issue{{Text: "请保存签收记录。"}}}}}
	rv := reviewInput{Question: "接下来呢", Matter: buildMatter("接下来呢", history)}
	if !rv.reported(fact) || rv.reported("请保存签收记录") || rv.reported("test@example.com") || rv.reported("甲…乙") {
		t.Error("fact lookup must use the original redacted user message")
	}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			if !strings.Contains(exchangeText(req), fact) {
				t.Fatal("main model lost prior message")
			}
			return invoke("s", searchStatutes, `{"query":"通知"}`), nil
		case 2:
			return invoke("d", submitAnswer, `{"issues":[{"status":"answered","text":"合成结论","citation_ids":["source-1"]}]}`), nil
		case 3:
			var b reviewInput
			if json.Unmarshal([]byte(req.Messages[1].Content), &b) != nil || !b.reported(fact) || b.reported("请保存签收记录") || strings.Contains(exchangeText(req), "test@example.com") {
				t.Error("verifier missing the same redacted fact")
			}
			return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"applied","quotes":[{"id":"source-1","quote":"合成测试内容"}],"facts":["我已经签收了通知"]}]}`), nil
		}
		return agent.Response{}, nil
	})
	r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "接下来呢"}, history)
	if r.StopReason != status.Completed || r.Status != status.Answered {
		t.Fatal(r)
	}
}

const pairDraft = `{"issues":[{"status":"guidance","text":"第一项"},{"status":"guidance","text":"第二项"}]}`
const pairChecks = `"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]},{"index":1,"verdict":"question","quotes":[],"facts":[]}]`

func TestWholeVerdictControlsSubmission(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		pass        bool
	}{
		{"accepted", `"whole":"passed",`, true},
		{"contradiction", `"whole":"failed","whole_reason":"两项矛盾",`, false},
		{"missing", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := agent.DefaultLimits()
			limits.ModelCalls = 2
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				if calls == 1 {
					return invoke("d", submitAnswer, pairDraft), nil
				}
				return invoke("v", "review_issues", "{"+tc.extra+pairChecks+"}"), nil
			})
			r, _ := New(model, &corpusFixture{}, limits, nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "两件事怎么办"}, nil)
			if calls != 2 || (r.StopReason == status.Completed) != tc.pass {
				t.Fatal(calls, r)
			}
			if tc.name == "missing" && (len(r.Issues) != 3 || r.Issues[2].Status != status.NeedsReview || !strings.Contains(r.Issues[2].Text, "整稿")) {
				t.Fatal("missing coverage warning", r)
			}
			if tc.name == "contradiction" && r.Status == status.Guidance {
				t.Fatal("conflicting draft published", r)
			}
		})
	}
}

func TestSplitReviewRequiresCurrentWholeDraft(t *testing.T) {
	for _, remaining := range []int{3, 4} {
		t.Run(fmt.Sprint(remaining), func(t *testing.T) {
			limits := agent.DefaultLimits()
			limits.MaxOutput = reviewTokensPerCitation
			limits.ModelCalls = remaining
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				if calls == 1 {
					return invoke("d", submitAnswer, pairDraft), nil
				}
				if calls == 4 {
					if req.Tools[0].Name != "review_draft" || !strings.Contains(exchangeText(req), "第一项") || !strings.Contains(exchangeText(req), "第二项") {
						t.Fatal("expected complete draft")
					}
					return invoke("w", "review_draft", `{"whole":"passed"}`), nil
				}
				var in reviewInput
				if err := json.Unmarshal([]byte(req.Messages[1].Content), &in); err != nil || len(in.Claims) != 1 {
					t.Fatal("expected split review")
				}
				// Even an affirmative answer from the first, partial batch cannot count.
				extra := ""
				if calls == 2 {
					extra = `"whole":"passed",`
				}
				return invoke("v", "review_issues", fmt.Sprintf(`{%s"checks":[{"index":%d,"verdict":"question","quotes":[],"facts":[]}]}`, extra, in.Claims[0].Index)), nil
			})
			var tokens int
			emit := NewEmitter("test", func(_ int64, p Part) {
				if p.Type == PartFinish {
					tokens = p.Tokens
				}
			})
			r, _ := New(model, &corpusFixture{}, limits, nil).WithApplicabilityReview().RunWithEvents(t.Context(), Input{Message: "两件事怎么办"}, nil, emit)
			if calls != remaining || tokens != 64*calls || (r.StopReason == status.Completed) != (remaining == 4) {
				t.Fatal(calls, tokens, r)
			}
			if remaining == 3 && len(r.Issues) != 3 {
				t.Fatal("expected partial fallback with notice", r)
			}
		})
	}
}

// An explicit whole-draft rejection is final for that ordered answer. A new
// working note alone cannot turn the same contradiction into a new draft.
func TestWholeRejectionRequiresContentChange(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint(change), func(t *testing.T) {
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				switch calls {
				case 1:
					return invoke("d", submitAnswer, pairDraft), nil
				case 2:
					return invoke("v", "review_issues", `{"whole":"failed","whole_reason":"两段矛盾",`+pairChecks+"}"), nil
				case 3:
					if !strings.Contains(req.Messages[len(req.Messages)-1].Content, "两段矛盾") {
						t.Fatal("missing whole feedback")
					}
					next := strings.Replace(pairDraft, `"issues"`, `"note":"新笔记","issues"`, 1)
					if change {
						next = strings.Replace(next, "第二项", "已修正", 1)
					}
					return invoke("again", submitAnswer, next), nil
				case 4:
					return invoke("verify", "review_issues", `{"whole":"passed",`+pairChecks+"}"), nil
				}
				t.Fatal("extra retry")
				return agent.Response{}, nil
			})
			r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "如何处理"}, nil)
			if change {
				if calls != 4 || r.StopReason != status.Completed || r.Issues[1].Text != "已修正" {
					t.Fatal(calls, r)
				}
			} else if calls != 3 || r.StopReason == status.Completed || r.Status == status.Guidance {
				t.Fatal(calls, r)
			}
		})
	}
}

func TestFactSourceDisambiguation(t *testing.T) {
	history := reports("甲说已经签收", "乙说已经签收")
	history[0].MessageID = "m1"
	history[1].MessageID = "m2"
	in := reviewInput{Question: "我没签收", Matter: buildMatter("", history), Statutes: map[string]candidate{"a": {Excerpt: "合成原文"}}}
	for _, tc := range []struct {
		fact, sources string
		accepted      bool
	}{
		{"已经签收", "[]", false},
		{"已经签收", `["m2"]`, true},
		{"已经签收", `["unknown"]`, false},
		{"甲说已经签收", `["m2"]`, false},
		{"甲说已经签收", `["m1","m2"]`, false},
		{"甲说已经签收", "[]", true},
		{"我没签收", `["current"]`, true},
		{"我没签收", `["m1"]`, false},
	} {
		var j judgment
		raw := fmt.Sprintf(`{"verdict":"applied","quotes":[{"id":"a","quote":"合成原文"}],"facts":[%q],"fact_sources":%s}`, tc.fact, tc.sources)
		if err := json.Unmarshal([]byte(raw), &j); err != nil {
			t.Fatal(err)
		}
		if in.supported(reviewClaim{IDs: []string{"a"}}, j) != tc.accepted {
			t.Errorf("%s %s", tc.fact, tc.sources)
		}
	}
}

func TestSummaryCannotCreateVerbatimQuote(t *testing.T) {
	turn := Turn{MessageID: "old", Message: strings.Repeat("甲", 110) + "真实原话" + strings.Repeat("乙", 110), Result: Result{Route: RouteAgent}}
	h := RestoreHistory(AppendReport(nil, turn), nil)
	in := reviewInput{Matter: buildMatter("", h)}
	if in.reported("甲…乙") || in.reported("真实原话") || !in.reported("甲甲") {
		t.Fatal("joined two fragments or invented missing text")
	}
}

func TestStreamFallbackAndBatchRespectCurrentTools(t *testing.T) {
	calls := 0
	src := &corpusFixture{found: []corpus.Citation{}}
	model := streamModelFunc(func(_ context.Context, req agent.Request, _ func(agent.Chunk)) (agent.Response, error) {
		calls++
		switch calls {
		case 1, 2, 3:
			return invoke(fmt.Sprint(calls), searchStatutes, fmt.Sprintf(`{"query":"测试%d"}`, calls)), nil
		case 4:
			return agent.Response{}, fmt.Errorf("stream unavailable")
		case 5:
			for _, tool := range req.Tools {
				if tool.Name == searchStatutes {
					t.Fatal("fallback advertised hidden tool")
				}
			}
			batch := invoke("hidden", searchStatutes, `{"query":"第四次"}`)
			batch.Message.ToolCalls = append(batch.Message.ToolCalls, invoke("other", "not_registered", "{}").Message.ToolCalls...)
			return batch, nil
		case 6:
			hidden, other := req.Messages[len(req.Messages)-2], req.Messages[len(req.Messages)-1]
			if hidden.ToolCallID != "hidden" || !strings.Contains(hidden.Content, "tool_unavailable") || other.ToolCallID != "other" || !strings.Contains(other.Content, "unknown_tool") {
				t.Fatal(hidden, other)
			}
			return invoke("d", submitAnswer, pairDraft), nil
		case 7:
			return invoke("v", "review_issues", `{"whole":"passed",`+pairChecks+"}"), nil
		}
		t.Fatal("extra calls")
		return agent.Response{}, nil
	})
	limits := agent.DefaultLimits()
	limits.Tokens = 128000
	r, _ := New(model, src, limits, nil).WithApplicabilityReview().RunWithEvents(t.Context(), Input{Message: "测试"}, nil, NewEmitter("t", func(int64, Part) {}))
	if src.searches != 3 || r.StopReason != status.Completed || calls != 7 {
		t.Fatal(src.searches, calls, r)
	}
}

func TestReviewCannotAnchorOmittedHistory(t *testing.T) {
	const fact = "已经核验出库"
	history := reports(strings.Repeat("甲", 900) + fact + strings.Repeat("乙", 900))
	in := reviewInput{Question: "请说明依据", Matter: buildMatter("", history), Claims: []reviewClaim{{Index: 0, Text: "合成结论", IDs: []string{"a"}}}, Statutes: map[string]candidate{"a": {ID: "a", Excerpt: "合成原文"}}}
	limits := agent.DefaultLimits()
	limits.Tokens = 9500
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if strings.Contains(req.Messages[1].Content, fact) {
			t.Fatal("fixture must force short history")
		}
		return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"applied","quotes":[{"id":"a","quote":"合成原文"}],"facts":["已经核验出库"]}]}`), nil
	})
	checked, _ := New(model, nil, limits, nil).review(t.Context(), in, agent.Result{}, nil)
	if calls == 0 || len(checked.Checks) != 0 {
		t.Fatal("reviewer did not receive the original fact", calls, checked)
	}
}

func TestSupplementalReviewCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("d", submitAnswer, pairDraft), nil
		case 2:
			return invoke("v", "review_issues", `{"whole":"not_checked",`+pairChecks+"}"), nil
		case 3:
			if req.Tools[0].Name != "review_draft" {
				t.Fatal("expected supplemental review")
			}
			cancel()
			return agent.Response{}, context.Canceled
		}
		t.Fatal("extra call")
		return agent.Response{}, nil
	})
	r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(ctx, Input{Message: "问两件事"}, nil)
	if calls != 3 || r.StopReason != status.UserCancelled || len(r.Issues) != 1 || r.Issues[0].Status != status.Cancelled {
		t.Fatal(calls, r)
	}
}

func TestWholeVerdictBoundToRevisedDraft(t *testing.T) {
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("d", submitAnswer, pairDraft), nil
		case 2:
			return invoke("v", "review_issues", `{"whole":"passed","checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]},{"index":1,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
		case 3:
			return invoke("d2", submitAnswer, strings.Replace(pairDraft, "第二项", "已修改", 1)), nil
		case 4:
			return invoke("v2", "review_issues", `{`+pairChecks+"}"), nil
		case 5:
			if req.Tools[0].Name != "review_draft" || strings.Contains(exchangeText(req), "第二项") || !strings.Contains(exchangeText(req), "已修改") {
				t.Fatal("wrong version")
			}
			return invoke("whole", "review_draft", `{"whole":"failed","whole_reason":"仍有遗漏"}`), nil
		}
		t.Fatal("extra call")
		return agent.Response{}, nil
	})
	r, _ := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "两件事"}, nil)
	if calls != 5 || r.StopReason == status.Completed || len(r.Issues) != 2 || r.Issues[0].Text != "第一项" || r.Issues[1].Status != status.InsufficientEvidence {
		t.Fatal(calls, r)
	}
}

func TestAnchorCorrectionCannotReverseWholeRejection(t *testing.T) {
	calls := 0
	limits := agent.DefaultLimits()
	limits.ModelCalls = 4
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"原文"}`), nil
		case 2:
			return invoke("d", submitAnswer, `{"issues":[{"status":"answered","text":"合成结论","citation_ids":["source-1"]},{"status":"guidance","text":"合成建议"}]}`), nil
		case 3:
			return invoke("v", "review_issues", `{"whole":"failed","whole_reason":"内容矛盾","checks":[{"index":0,"verdict":"rule","quotes":[{"id":"source-1","quote":"错误摘录"}],"facts":[]},{"index":1,"verdict":"question","quotes":[],"facts":[]}]}`), nil
		case 4:
			return invoke("fix", "review_issues", `{"whole":"passed","checks":[{"index":0,"verdict":"rule","quotes":[{"id":"source-1","quote":"合成测试内容"}],"facts":[]}]}`), nil
		}
		t.Fatal("extra call")
		return agent.Response{}, nil
	})
	r, _ := New(model, &corpusFixture{}, limits, nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "请回答两项"}, nil)
	if calls != 4 || r.StopReason == status.Completed || r.Status == status.Answered {
		t.Fatal(calls, r)
	}
}
