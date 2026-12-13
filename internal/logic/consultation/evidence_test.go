package consultation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestCaseCannotAloneSupportAnswered(t *testing.T) {
	state := newRunState(nil, corpus.Snapshot{})
	state.byID["judgment"] = corpus.Citation{ID: "judgment", DocumentType: corpus.DocumentCase}
	state.read["judgment"] = true
	_, err := state.submit(t.Context(), json.RawMessage(`{
		"issues":[{"status":"answered","text":"测试","citation_ids":["judgment"]}]
	}`))
	var rejected agent.Rejection
	if !errors.As(err, &rejected) || rejected.Code != status.InvalidCitation {
		t.Fatalf("unsupported case-only answer: %v", err)
	}
}

func TestUndeliveredEvidenceCannotSupportAnswered(t *testing.T) {
	state := newRunState(nil, corpus.Snapshot{})
	state.byID["statute"] = corpus.Citation{
		ID: "statute", DocumentType: corpus.DocumentStatute, Excerpt: strings.Repeat("\x01", 4096),
	}
	var calls int
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			return invoke("read", getEvidence, `{"id":"statute"}`), nil
		}
		if calls == 2 && req.Messages[len(req.Messages)-1].Content != `{"error":"tool_failed"}` {
			t.Fatal("expected the oversized tool payload to be rejected")
		}
		return invoke("answer", submitAnswer, `{"issues":[{"status":"answered","text":"测试","citation_ids":["statute"]}]}`), nil
	})
	runner, err := agent.New(model, state.tools(), agent.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	result := runner.Run(t.Context(), agent.Message{Role: agent.RoleUser, Content: "问题"}, nil, nil)
	if result.StopReason != status.TerminalRejected || state.read["statute"] {
		t.Fatalf("undelivered evidence accepted: %+v", result)
	}
}

func TestContextCompactsOldSearchAndRetainsLatestEvidence(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{{
		ID: "statute", Title: strings.Repeat("法", 600), Excerpt: "完整原文", DocumentType: corpus.DocumentStatute,
	}}}
	input := Input{Message: "如何处理合同纠纷？"}
	limits := agent.DefaultLimits()
	var fullCost, calls int
	run := func(expectCompact bool) Result {
		calls = 0
		model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
			calls++
			switch calls {
			case 1:
				return invoke("search", searchStatutes, `{"query":"合同争议"}`), nil
			case 2:
				return invoke("read", getEvidence, `{"id":"statute"}`), nil
			case 3:
				fullCost = agent.EstimateRequest(req)
				search, read := req.Messages[len(req.Messages)-3], req.Messages[len(req.Messages)-1]
				if search.ToolCallID != "search" || read.ToolCallID != "read" || !strings.Contains(read.Content, "完整原文") {
					t.Fatalf("tool history lost its call IDs or evidence: search=%q read=%q", search.ToolCallID, read.ToolCallID)
				}
				if strings.Contains(search.Content, `"compacted":true`) != expectCompact {
					t.Fatalf("unexpected compacted state for search result, expect %t", expectCompact)
				}
				return invoke("answer", submitAnswer, `{"issues":[{"status":"answered","text":"测试","citation_ids":["statute"]}]}`), nil
			default:
				t.Fatal("unexpected model call")
				return agent.Response{}, nil
			}
		})
		result, _ := New(model, source, limits, nil).Run(t.Context(), input, nil)
		return result
	}
	if result := run(false); result.StopReason != status.Completed {
		t.Fatalf("unexpected probe result: %+v", result)
	}
	limits.Tokens = fullCost + 2*64 - 1
	if result := run(true); result.StopReason != status.Completed {
		t.Fatalf("compacted context did not complete: %+v", result)
	}
}

func TestWageSpecificClaimsNeedDirectSupport(t *testing.T) {
	texts := []string{"可以向劳动行政部门投诉", "可以申请支付令", "用人单位所在地仲裁委员会管辖"}
	for _, claim := range []string{"向公司所在地的劳动行政部门投诉", "向工作地劳动监察投诉"} {
		if claimGap(claim, texts) == "" {
			t.Errorf("accepted unsupported detail: %s", claim)
		}
	}
	if paymentOrderGap("可以申请支付令。公司不提异议就生效。", texts) == "" {
		t.Fatal("accepted unsupported effect of order")
	}
	if gap := claimGap("向劳动行政部门投诉", texts); gap != "" {
		t.Errorf("rejected supported claim: %s", gap)
	}
}

func TestLongEvidenceBatchDeliversWholeArticlesOnly(t *testing.T) {
	s := newRunState(nil, corpus.Snapshot{})
	ids := []string{}
	for _, key := range "abcdefghij" {
		id := string(key)
		ids = append(ids, id)
		s.byID[id] = corpus.Citation{ID: id, Excerpt: strings.Repeat("文", 1200)}
	}
	args, err := json.Marshal(map[string][]string{"ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.get(t.Context(), args)
	if err != nil || len(raw) > agent.MaxToolPayload {
		t.Fatalf("batch: %v (%d bytes)", err, len(raw))
	}
	s.markRead(raw)
	var docs []corpus.Citation
	if err := json.Unmarshal(raw, &docs); err != nil {
		t.Fatal(err)
	}
	if len(docs) == 0 || len(docs) >= len(ids) || len(s.read) != len(docs) {
		t.Fatalf("read: %v", s.read)
	}
	for i, doc := range docs {
		if doc.Excerpt != s.byID[ids[i]].Excerpt || !s.read[ids[i]] {
			t.Fatal("incomplete evidence")
		}
	}
	for _, id := range ids[len(docs):] {
		if s.read[id] {
			t.Fatal("marked unseen article read")
		}
	}
}
