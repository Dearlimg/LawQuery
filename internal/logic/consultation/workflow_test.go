package consultation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestWorkflowRevisionReopensInvestigation(t *testing.T) {
	f := &answerFeedback{}
	h := &turnHooks{}
	stopped := false
	h.limitAnswers(f, func() { stopped = true })
	f.move(investigate)
	f.move(validate)
	h.observe(agent.Event{Kind: agent.EventTool, Tool: submitAnswer, Code: status.NeedsReview})
	if f.phase != revise || stopped {
		t.Fatal(f.phase)
	}
	req := h.beforeModel(agent.Request{Tools: []agent.Definition{{Name: "review_answer"}, {Name: searchStatutes}, {Name: submitAnswer}}})
	if len(req.Tools) != 2 || req.Tools[0].Name != searchStatutes {
		t.Fatal(req.Tools)
	}
	h.observe(agent.Event{Kind: agent.EventTool, Tool: searchStatutes, Code: status.OK})
	if f.phase != investigate {
		t.Fatal(f.phase)
	}
	f.move(validate)
	h.observe(agent.Event{Kind: agent.EventTool, Tool: submitAnswer, Code: status.NeedsReview})
	if !stopped || f.finish(status.Completed) != status.TerminalRejected {
		t.Fatal("unapproved revision escaped")
	}
	f.move(investigate)
	if f.phase != finalize {
		t.Fatal("reopened terminal workflow")
	}
}

func TestWorkflowEarlyClarification(t *testing.T) {
	calls := 0
	m := modelFunc(func(_ context.Context, r agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			return invoke("ask", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"具体发生了什么？","citation_ids":[]}]}`), nil
		}
		if calls != 2 || r.Tools[0].Name != "review_issues" {
			t.Fatal(calls)
		}
		return invoke("v", "review_issues", `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
	})
	source := &corpusFixture{}
	r, _ := New(m, source, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "我有个纠纷"}, nil)
	if calls != 2 || source.searches != 0 || r.StopReason != status.Completed {
		t.Fatal(calls, r.StopReason)
	}
}

func TestWorkflowEquivalentLookup(t *testing.T) {
	source := &corpusFixture{}
	s := newRunState(source, corpus.Snapshot{ID: "snapshot"})
	q := corpus.Query{StatuteName: "测试法", Article: "第十二条"}
	find := func() {
		if _, err := s.find(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	find()
	q.Article = "12"
	find()
	if source.searches != 1 {
		t.Fatal(source.searches)
	}
	q.ApplicableDate = "2025-01-01"
	find()
	q.Topics = []string{"主题"}
	find()
	q.Article = "12-1"
	find()
	if source.searches != 4 {
		t.Fatal(source.searches)
	}
}

func TestWorkflowSearchTimeRiskIsAdvisory(t *testing.T) {
	limits := agent.DefaultLimits()
	h := &turnHooks{}
	b := h.useBudget(nil, limits)
	b.feedback = &answerFeedback{state: newRunState(nil, corpus.Snapshot{})}
	b.deadline = time.Now().Add(20 * time.Second)
	b.progress.statuteRounds = 1
	h.observe(agent.Event{Kind: agent.EventTool, Tool: searchStatutes, Code: status.OK, Duration: 10 * time.Second})
	req := agent.Request{Messages: []agent.Message{{Role: agent.RoleSystem}}, Tools: []agent.Definition{{Name: searchStatutes}, {Name: submitAnswer}}}
	out := h.beforeModel(req)
	if !strings.Contains(out.Messages[0].Content, "来不及复核") || len(out.Tools) != 2 {
		t.Fatal(out)
	}
}

func TestWorkflowAnchorsBoundToDraftAndSource(t *testing.T) {
	state := newRunState(nil, corpus.Snapshot{})
	state.byID["a"] = corpus.Citation{ID: "a", Excerpt: "允许提交。必须签名。", DocumentType: corpus.DocumentStatute}
	state.read["a"] = true
	issues := []Issue{{Text: "允许提交。", Status: status.Answered, CitationIDs: []string{"a"}}}
	in := state.reviewData(matterState{}, issues)
	limits := agent.DefaultLimits()
	def := reviewTool(in.Claims...).Definition
	turn, _, anchors := in.pack(limits, def)
	var key string
	for k, q := range anchors {
		if q.Quote == "允许提交。" {
			key = k
		}
	}
	if key == "" || !strings.Contains(turn.Question.Content, key) {
		t.Fatal(anchors)
	}
	issues[0].Text = "必须签名。"
	_, _, changed := state.reviewData(matterState{}, issues).pack(limits, def)
	for _, tc := range []struct {
		refs reviewAnchors
		id   string
		want bool
	}{{anchors, "a", true}, {anchors, "b", false}, {changed, "a", false}, {nil, "a", false}} {
		batch := judgments{Checks: []judgment{{Verdict: "rule", Quotes: []passageQuote{{ID: tc.id, Quote: key}}}}}
		tc.refs.resolve(batch)
		if in.supported(in.Claims[0], batch.Checks[0]) != tc.want {
			t.Fatal(tc)
		}
	}
	plain, _ := in.fit(limits, def)
	limits.Tokens = agent.EstimateRequest(agent.Request{Messages: []agent.Message{plain.System[0], plain.Question}, Tools: []agent.Definition{def}, MaxOutput: limits.MaxOutput})
	tight, sent, labels := in.pack(limits, def)
	var shown reviewInput
	if len(sent) != 1 || len(labels) != 0 || json.Unmarshal([]byte(tight.Question.Content), &shown) != nil || shown.Statutes["a"].Excerpt != state.byID["a"].Excerpt {
		t.Fatal("optional labels displaced evidence")
	}
}

func TestReviewFormatClassification(t *testing.T) {
	for raw, want := range map[string]string{"{}{}": "multiple", "{}x": "trailing", "{": "incomplete", "[]": "non_object", "{}": "object", "bad": "syntax"} {
		if got := reviewJSONShape(raw); got != want {
			t.Fatal(got, want)
		}
	}
}

func TestWorkflowReviewRecoversFormatWithoutChangingVerdict(t *testing.T) {
	for _, verdict := range []string{"mixed", "rule"} {
		t.Run(verdict, func(t *testing.T) {
			in := reviewInput{draft: "version", ParagraphCount: 1, Question: "如何办理", Claims: []reviewClaim{{Index: 0, Text: "可以办理。", IDs: []string{"a"}}}, Statutes: map[string]candidate{"a": {ID: "a", Excerpt: "可申请办理。"}}}
			calls := 0
			m := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				if calls == 1 {
					return invoke("bad", "review_issues", `{"checks":[]}{"private":"sensitive-value"}`), nil
				}
				if calls != 2 {
					t.Fatal("unexpected additional review")
				}
				raw := req.Messages[1].Content
				if strings.Contains(raw, "sensitive-value") || !strings.Contains(raw, "同一个对象") {
					t.Fatal("unsafe or missing diagnostic")
				}
				var shown reviewInput
				if err := json.Unmarshal([]byte(raw), &shown); err != nil {
					t.Fatal(err)
				}
				key, _, ok := strings.Cut(strings.TrimPrefix(shown.Statutes["a"].Excerpt, "【"), "】")
				if !ok || !strings.HasPrefix(key, "@") {
					t.Fatal("missing label")
				}
				return invoke("repair", "review_issues", `{"whole":"passed","checks":[{"index":0,"verdict":"`+verdict+`","quotes":[{"id":"a","quote":"`+key+`"}],"facts":[]}]}`), nil
			})
			checked, used := New(m, nil, agent.DefaultLimits(), nil).review(t.Context(), in, agent.Result{}, nil)
			if used.ModelCalls != 2 || len(checked.Checks) != 1 {
				t.Fatal(used, checked)
			}
			j := checked.Checks[0]
			if j.Verdict != verdict || len(j.Quotes) != 1 || j.Quotes[0].Quote != "可申请办理。" || in.supported(in.Claims[0], j) != (verdict == "rule") {
				t.Fatal(j)
			}
		})
	}
}
