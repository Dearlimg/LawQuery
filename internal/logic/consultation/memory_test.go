package consultation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestAccountMemorySuggestion(t *testing.T) {
	const pref = "以后先列步骤"
	const question = "以后先列步骤，我想问押金问题。"
	for _, tc := range []struct {
		name, quote, scope, kind string
		guest, accept            bool
	}{
		{name: "source", quote: pref, scope: "account", kind: "structure", accept: true},
		{name: "fact", quote: "我想问押金问题", scope: "conversation", kind: "fact", accept: true},
		{name: "wrong scope", quote: pref, scope: "account", kind: "fact"},
		{name: "assistant inference", quote: "喜欢列表", scope: "account", kind: "structure"},
		{name: "guest", guest: true, quote: pref, scope: "account", kind: "structure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				tools, _ := json.Marshal(req.Tools)
				if strings.Contains(string(tools), "memory_suggestion") == tc.guest {
					t.Fatal("incorrect tool scope")
				}
				if req.Messages[len(req.Messages)-1].Content != question {
					t.Fatal("question changed")
				}
				if tc.guest && strings.Contains(req.Messages[0].Content, "memory_suggestion") {
					t.Fatal("guest saw account instructions")
				}
				args := `{"issues":[{"status":"needs_clarification","text":"是租房押金吗？","citation_ids":[]}]`
				if !tc.guest {
					args += `,"memory_suggestion":{"scope":"` + tc.scope + `","kind":"` + tc.kind + `","quote":"` + tc.quote + `"}`
				}
				return invoke("done", submitAnswer, args+"}"), nil
			})
			ctx := WithPreparedRun(t.Context(), PreparedRun{SignedIn: !tc.guest})
			result, code := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).Run(ctx, Input{Message: question}, nil)
			if code != status.OK || result.StopReason != status.Completed || calls != 1 {
				t.Fatalf("unexpected answer: %+v", result)
			}
			if (result.MemorySuggestion != nil) != tc.accept {
				t.Fatalf("suggestion = %+v", result.MemorySuggestion)
			}
			if tc.accept && result.MemorySuggestion.Quote != tc.quote {
				t.Fatal("not the source quote")
			}
			if result.AsCancelled().MemorySuggestion != nil {
				t.Fatal("cancelled proposal")
			}
		})
	}
}

func TestPreferencesAreNotEvidence(t *testing.T) {
	const preference = "先说结论，再列要点"
	const question = "怎么办？"
	ctx := WithPreparedRun(t.Context(), PreparedRun{SignedIn: true, Preferences: []Preference{
		{Kind: "structure", Text: preference},
		{Kind: "tone", Text: "用通俗话 demo@example.com"},
		{Kind: "fact", Text: "不应跨事项"},
	}})
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		raw, _ := json.Marshal(req.Messages)
		if strings.Contains(string(raw), "demo@example.com") || strings.Contains(string(raw), "不应跨事项") {
			t.Fatal("unredacted preference")
		}
		if calls == 1 {
			if !strings.Contains(string(raw), preference) || strings.Contains(req.Messages[0].Content, preference) {
				t.Fatal("preference missing or in system prompt")
			}
			return invoke("submit", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"能补充经过吗？","citation_ids":[]}]}`), nil
		}
		if strings.Contains(string(raw), preference) {
			t.Fatal("account preference leaked into review")
		}
		return invoke("check", "review_issues", `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`), nil
	})
	service := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview()
	result, _ := service.Run(ctx, Input{Message: question}, nil)
	if result.StopReason != status.Completed || calls != 2 {
		t.Fatalf("review failed: %+v", result)
	}
}
