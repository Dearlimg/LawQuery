package consultation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestOverlapAcrossGrowingBatches(t *testing.T) {
	var p retrievalProgress
	p.attach(nil)
	deliver := func(ids string) {
		var docs []candidate
		for _, id := range ids {
			docs = append(docs, candidate{ID: string(id), DocumentType: corpus.DocumentStatute})
		}
		raw, _ := json.Marshal(docs)
		p.record(searchStatutes, raw)
		p.advance(nil)
	}
	deliver("abcd")
	deliver("abce")
	if p.explorationHint() != "" {
		t.Fatal("single overlap warned too early")
	}
	deliver("abcf")
	if p.stalled != 0 || !strings.Contains(p.explorationHint(), "候选重复") {
		t.Fatal(p)
	}
	deliver("ghij")
	if p.explorationHint() != "" {
		t.Fatal("new direction did not reset overlap")
	}
}

func TestEmptyLookupsDoNotDisableExploration(t *testing.T) {
	var p retrievalProgress
	p.attach(nil)
	for range suggestChangeAfter {
		p.record(lookupStatute, json.RawMessage("[]"))
	}
	if p.coverageGap() {
		t.Fatal("cannot rely on unread evidence")
	}
	p.record(searchStatutes, json.RawMessage(`[{"id":"x","excerpt":"已读依据","document_type":"statute"}]`))
	p.advance(nil)
	if !p.coverageGap() {
		t.Fatal(p)
	}
	req := agent.Request{Tools: []agent.Definition{{Name: lookupStatute}, {Name: searchStatutes}, {Name: getEvidence}, {Name: submitAnswer}}}
	if len(p.limitEmptySearches(req).Tools) != len(req.Tools) {
		t.Fatal("advisory disabled tools")
	}
}

func TestMixedFragmentFeedbackRequiresFreshReview(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{{ID: "a", Excerpt: "符合条件可以申请。", DocumentType: corpus.DocumentStatute}}}
	calls := 0
	m := modelFunc(func(_ context.Context, r agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"申请条件"}`), nil
		case 2:
			return invoke("draft", submitAnswer, `{"issues":[{"status":"answered","text":"符合条件可以申请，保证获批。","citation_ids":["a"]}]}`), nil
		case 3:
			return invoke("deny", "review_issues", `{"whole":"failed","checks":[{"index":0,"verdict":"mixed","unsupported_parts":[2,2,99],"quotes":[],"facts":[]}]}`), nil
		case 4:
			raw := r.Messages[len(r.Messages)-1].Content
			if !strings.Contains(raw, `"unsupported_fragments":["保证获批"]`) {
				t.Fatal(raw)
			}
			return invoke("fix", submitAnswer, `{"issues":[{"status":"answered","text":"符合条件可以申请。","citation_ids":["a"]}]}`), nil
		case 5:
			return invoke("pass", "review_issues", `{"whole":"passed","checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"符合条件可以申请"}],"facts":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	result, _ := New(m, source, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "如何申请？"}, nil)
	if result.StopReason != status.Completed || calls != 5 || len(result.Issues) != 1 || result.Issues[0].Text != "符合条件可以申请。" {
		t.Fatal(calls, result)
	}
	if (reviewInput{}).supported(reviewClaim{Question: true}, judgment{Verdict: "question", UnsupportedParts: []int{1}}) {
		t.Fatal("conflicting verdict bypassed review")
	}
}

func TestCatalogDeliveryAdvisesOnlyOnCoverageGap(t *testing.T) {
	state := newRunState(nil, corpus.Snapshot{})
	budget := turnBudget{feedback: &answerFeedback{state: state}, left: agent.Reserve{ModelCalls: 20, ToolCalls: 40, Tokens: 128000}}
	p := &budget.progress
	previous := false
	tools := []agent.Tool{{Definition: agent.Definition{Name: listStatutes}, OnSuccess: func(json.RawMessage) { previous = true }}}
	p.attach(tools)
	p.record(lookupStatute, json.RawMessage("[]"))
	p.record(searchStatutes, json.RawMessage(`[{"id":"a","excerpt":"已读依据","document_type":"statute"}]`))
	if p.coverageGap() {
		t.Fatal("one empty lookup without catalog is insufficient")
	}
	tools[0].OnSuccess(json.RawMessage(`{"statutes":[],"next_offset":16}`))
	if !previous || p.coverageGap() {
		t.Fatal("partial page incorrectly counted as full catalog")
	}
	tools[0].OnSuccess(json.RawMessage(`{"statutes":[],"complete_catalog":true}`))
	if !p.coverageGap() || len(p.read) != 1 {
		t.Fatal("catalog must not create evidence or discard callback")
	}
	req := agent.Request{Messages: []agent.Message{{Role: agent.RoleSystem}}, Tools: []agent.Definition{{Name: lookupStatute}, {Name: submitAnswer}}}
	got := budget.beforeModel(req)
	assertHint(t, got, "已见完整目录", "不借用相邻法条", "核对别名")
	if len(got.Tools) != 2 || agent.EstimateRequest(got)-agent.EstimateRequest(req) > reviewHintBytes {
		t.Fatal(got)
	}
	req.Tools = req.Tools[1:]
	got = budget.beforeModel(req)
	assertHint(t, got, "仅可提交")
	if strings.Contains(got.Messages[0].Content, "值得补查") {
		t.Fatal("terminal request encourages exploration")
	}
}

type coverageFixture struct {
	corpusFixture
	docs []corpus.Coverage
}

func (f *coverageFixture) Catalog(_ context.Context, _ corpus.Snapshot, offset int) ([]corpus.Coverage, error) {
	return f.docs[min(offset, len(f.docs)):], nil
}

func TestCatalogCompletenessAndTitleComparison(t *testing.T) {
	f := &coverageFixture{docs: []corpus.Coverage{{Title: "甲规范", Articles: 3}}}
	f.found = []corpus.Citation{}
	s := newRunState(f, corpus.Snapshot{ID: "release", VerifiedOn: "2026-01-01"})
	for _, q := range []corpus.Query{
		{StatuteName: "甲规范", Article: "12"},
		{StatuteName: "乙规范", Article: "12"},
		{StatuteName: "乙规范", Article: "13"},
		{StatuteName: "丙规范", Article: "12", ApplicableDate: "2025-01-01"},
		{Keyword: "搜索词"},
	} {
		if _, err := s.find(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	check := func(args string, complete bool) {
		t.Helper()
		raw, err := s.catalogTool(f).Run(t.Context(), json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		var p struct {
			Complete bool     `json:"complete_catalog"`
			Missing  []string `json:"empty_lookups_without_title_match"`
		}
		if json.Unmarshal(raw, &p) != nil || p.Complete != complete {
			t.Fatal(string(raw))
		}
		if !complete && len(p.Missing) > 0 || complete && (len(p.Missing) != 1 || p.Missing[0] != "乙规范") {
			t.Fatal(p)
		}
	}
	check("{}", true)
	check(`{"offset":1}`, false)
	f.docs = make([]corpus.Coverage, corpus.CatalogPageSize+1)
	check("{}", false)
	f.docs = []corpus.Coverage{{Title: strings.Repeat("长", agent.MaxToolPayload)}}
	check("{}", false)
}

func TestSecondaryClaimCannotBypassRecheck(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{{ID: "a", Excerpt: "可以申请。", DocumentType: corpus.DocumentStatute}}}
	calls := 0
	m := modelFunc(func(_ context.Context, r agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"办理申请"}`), nil
		case 2:
			return invoke("draft", submitAnswer, `{"issues":[{"issue_id":"main","status":"answered","text":"可以申请。","citation_ids":["a"]},{"issue_id":"extra","status":"answered","text":"提交申请，即获批准。","citation_ids":["a"]}]}`), nil
		case 3:
			return invoke("v", "review_issues", `{"whole":"failed","checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"可以申请"}],"facts":[]},{"index":1,"verdict":"mixed","unsupported_parts":[2],"quotes":[],"facts":[]}]}`), nil
		case 4:
			raw := r.Messages[len(r.Messages)-1].Content
			if !strings.Contains(raw, "已有通过的法律段") || !strings.Contains(raw, "用户明确要求的独立问题") {
				t.Fatal(raw)
			}
			return invoke("rev", submitAnswer, `{"issues":[{"issue_id":"main","status":"answered","text":"可以申请。","citation_ids":["a"]},{"issue_id":"extra","status":"guidance","text":"交上去后必然获批。","citation_ids":[]}]}`), nil
		case 5:
			return invoke("deny", "review_issues", `{"whole":"failed","checks":[{"index":1,"verdict":"mixed","quotes":[],"facts":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	result, _ := New(m, source, agent.DefaultLimits(), nil).WithApplicabilityReview().Run(t.Context(), Input{Message: "能否申请？"}, nil)
	if calls != 5 || result.StopReason != status.TerminalRejected {
		t.Fatal(calls, result.StopReason)
	}
	for _, item := range result.Issues {
		if strings.Contains(item.Text, "必然获批") {
			t.Fatal(item)
		}
	}
}
