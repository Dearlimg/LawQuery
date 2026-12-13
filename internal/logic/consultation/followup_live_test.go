//go:build live

package consultation

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/deepseek"
)

type followupCorpus struct {
	queries      []string
	contractOnly bool
}

func (*followupCorpus) Active(context.Context) (corpus.Snapshot, error) {
	return corpus.Snapshot{ID: "followup", VerifiedOn: "2026-12-11"}, nil
}

func (f *followupCorpus) Find(_ context.Context, _ corpus.Snapshot, query corpus.Query) ([]corpus.Citation, error) {
	f.queries = append(f.queries, query.Keyword)
	sources := []corpus.Citation{
		{
			ID: "contract", Title: "中华人民共和国民法典", Article: "577",
			DocumentType: corpus.DocumentStatute,
			Excerpt:      "一方不履行合同义务或者履行合同义务不符合约定的，应当承担继续履行、采取补救措施或者赔偿损失等违约责任。",
		},
		{
			ID: "procedure", Title: "中华人民共和国民事诉讼法", Article: "66",
			DocumentType: corpus.DocumentStatute,
			Excerpt:      "证据包括当事人的陈述、书证、物证、视听资料、电子数据、证人证言、鉴定意见和勘验笔录。证据必须查证属实，才能作为认定事实的根据。",
		},
	}
	if f.contractOnly {
		return sources[:1], nil
	}
	return sources, nil
}

func TestLiveLatestQuestionRelevance(t *testing.T) {
	key := strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
	if key == "" {
		t.Skip("DEEPSEEK_API_KEY not set")
	}
	model := deepseek.New("https://api.deepseek.com/chat/completions", key, "deepseek-flash", 18*time.Second)
	history := []Turn{{
		Message: "双方签了合同，对方一直不履行，我可以怎么办？",
		Result: Result{Route: RouteAgent, Status: status.Answered, Issues: []Issue{{
			Status: status.Answered,
			Text:   "你可以先书面催告。准备时可先收集两类记录：\n1. 双方签署的合同。\n2. 催告送达回执，用来说明催告是否送达。",
		}}},
	}}
	for _, tc := range []struct {
		name, question string
		queryTerms     []string
		openingTerms   []string
		contractOnly   bool
	}{
		{
			name: "materials", question: "我要准备什么材料吗？",
			queryTerms:   []string{"证据", "材料", "举证"},
			openingTerms: []string{"材料", "证据", "合同文本", "合同原件", "合同书"},
		},
		{
			name: "assistant reference", question: "你说的第二项要怎么保存？",
			queryTerms:   []string{"送达", "催告", "回执"},
			openingTerms: []string{"送达", "催告", "回执"},
		},
		{
			name: "materials with only contract law", question: "我要准备什么材料吗？",
			queryTerms:   []string{"证据", "材料", "举证"},
			openingTerms: []string{"材料", "证据", "合同文本", "合同原件", "合同书"},
			contractOnly: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &followupCorpus{contractOnly: tc.contractOnly}
			service := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview()
			emit := NewEmitter("", func(int64, Part) {})
			result, code := service.RunWithEvents(t.Context(), Input{Message: tc.question}, history, emit)
			t.Logf("queries=%q issues=%+v", source.queries, result.Issues)
			if code != status.OK || result.Status != status.Answered || len(result.Issues) == 0 ||
				len(source.queries) == 0 || !containsAny(source.queries[0], tc.queryTerms) {
				t.Fatalf("first retrieval missed latest intent: code=%s status=%s stop=%s", code, result.Status, result.StopReason)
			}
			opening, _, _ := strings.Cut(result.Issues[0].Text, "。")
			if !containsAny(opening, tc.openingTerms) {
				t.Fatalf("first issue does not answer the follow-up: %q", opening)
			}
			if tc.contractOnly {
				answer := result.Issues[0].Text
				if !strings.Contains(answer, "\n2.") ||
					!containsAny(answer, []string{"核实", "核对", "确认", "具体要求", "具体提交"}) {
					t.Fatalf("expected a practical checklist and a qualification about filing requirements: %q", answer)
				}
			}
		})
	}
	t.Run("missing referent", func(t *testing.T) {
		source := &followupCorpus{}
		service := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview()
		result, code := service.Run(t.Context(), Input{Message: "你说的第二项要怎么保存？"}, nil)
		t.Logf("queries=%q issues=%+v", source.queries, result.Issues)
		if code != status.OK || result.Status != status.NeedsClarification || len(source.queries) != 0 {
			t.Fatalf("unresolved reference should be clarified before retrieval: code=%s status=%s", code, result.Status)
		}
	})
}

func containsAny(text string, fragments []string) bool {
	for _, fragment := range fragments {
		if strings.Contains(text, fragment) {
			return true
		}
	}
	return false
}
