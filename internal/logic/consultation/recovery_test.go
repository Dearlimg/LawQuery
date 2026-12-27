package consultation

import (
	"context"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestWageRecovery(t *testing.T) {
	const question = "公司拖欠工资，我可以怎么处理？"
	for _, mode := range []string{"mixed", "rejected", "failedReview", "limited"} {
		t.Run(mode, func(t *testing.T) {
			source := &corpusFixture{found: []corpus.Citation{
				{ID: "a", Title: mediationLaw, Article: "9", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: "用人单位违反国家规定，拖欠或者未足额支付劳动报酬，或者拖欠工伤医疗费、经济补偿或者赔偿金的，劳动者可以向劳动行政部门投诉，劳动行政部门应当依法处理。"},
				{ID: "b", Title: mediationLaw, Article: "5", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: "不愿调解、调解不成或者达成调解协议后不履行的，可以向劳动争议仲裁委员会申请仲裁；"},
			}}
			calls := 0
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				switch calls {
				case 1:
					if req.Messages[len(req.Messages)-1].Content != map[bool]string{true: "回答呢？", false: question}[mode == "rejected"] {
						t.Fatal("lost original question")
					}
					return invoke("s", searchStatutes, `{"query":"拖欠工资"}`), nil
				case 2, 3:
					if mode == "rejected" {
						return invoke("bad", submitAnswer, `{"issues":[{"status":"answered","text":"无效引用","citation_ids":["x"]}]}`), nil
					}
					if calls == 2 {
						return invoke("d", submitAnswer, `{"issues":[{"status":"answered","text":"可以向劳动行政部门投诉，一定能拿到赔偿。","citation_ids":["a"]}]}`), nil
					}
					return invoke("audit", "review_issues", `{"checks":[{"index":0,"verdict":"missing_condition","quotes":[],"facts":[]}]}`), nil
				case 4:
					if req.Messages[len(req.Messages)-1].Role != agent.RoleTool {
						t.Fatal("expected agent repair")
					}
					return invoke("new", submitAnswer, `{"issues":[
 {"status":"answered","text":"可以向劳动行政部门投诉。","citation_ids":["a"]},
 {"status":"answered","text":"不愿调解时可以申请仲裁。","citation_ids":["b"]}]}`), nil
				case 5:
					if mode == "limited" || req.Tools[0].Name != "review_issues" || strings.Contains(req.Messages[1].Content, "一定能") {
						t.Fatal("unsafe recovery")
					}
					if mode == "failedReview" {
						return invoke("deny", "review_issues", `{"checks":[{"index":0,"verdict":"unsupported","quotes":[],"facts":[]},{"index":1,"verdict":"wrong_scope","quotes":[],"facts":[]}]}`), nil
					}
					return invoke("check", "review_issues", `{"whole":"passed","checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"劳动者可以向劳动行政部门投诉"}],"facts":[]},{"index":1,"verdict":"rule","quotes":[{"id":"b","quote":"可以向劳动争议仲裁委员会申请仲裁"}],"facts":[]}]}`), nil
				}
				t.Fatal(calls)
				return agent.Response{}, nil
			})
			limits := agent.DefaultLimits()
			if mode == "failedReview" {
				limits.ModelCalls = 5
			}
			if mode == "limited" {
				limits.ModelCalls = 3
			}
			input := Input{Message: question}
			var history []Turn
			if mode == "rejected" {
				input.Message = "回答呢？"
				history = []Turn{{Message: question, Result: Result{Route: RouteAgent, Status: status.InsufficientEvidence}}}
			}
			r, code := New(model, source, limits, nil).WithApplicabilityReview().Run(t.Context(), input, history)
			if mode == "rejected" {
				if calls != 3 || code != status.OK || r.Status != status.RetrievalOnly || r.StopReason != status.TerminalRejected || strings.Contains(r.Issues[0].Text, "无效引用") {
					t.Fatal(calls, r)
				}
				return
			}
			if mode == "limited" || mode == "failedReview" {
				if r.Status == status.Answered || len(r.Citations) > 0 || mode == "failedReview" && calls != 5 {
					t.Fatal(calls, r)
				}
				return
			}
			if code != status.OK || r.Status != status.Answered || len(r.Citations) != 2 || len(r.Issues) != 2 || !strings.Contains(r.Issues[0].Text, "投诉") || !strings.Contains(r.Issues[1].Text, "仲裁") {
				t.Fatal(calls, r)
			}
		})
	}
}

func TestConciseRecoveryWithReadEvidenceOnly(t *testing.T) {
	source := &corpusFixture{found: []corpus.Citation{
		{ID: "a", Topic: "rental", DocumentType: corpus.DocumentStatute, Excerpt: "当事人可以申请调解。"},
		{ID: "b", Topic: "rental", DocumentType: corpus.DocumentStatute, Excerpt: strings.Repeat("未读干扰资料。", 60)},
	}}
	calls := 0
	model := streamModelFunc(func(_ context.Context, req agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("s", searchStatutes, `{"query":"租房押金"}`), nil
		case 2:
			return invoke("r", getEvidence, `{"ids":["a"]}`), nil
		case 3:
			resp := invoke("d", submitAnswer, `{"issues":[{"status":"answered","text":"申请调解一定能拿回押金。","citation_ids":["a"]}]}`)
			call := resp.Message.ToolCalls[0]
			emit(agent.Chunk{ToolCallIndex: 0, ToolCallID: call.ID, ToolName: call.Function.Name, ArgumentsDelta: call.Function.Arguments})
			return resp, nil
		case 4:
			return invoke("audit", "review_issues", `{"checks":[{"index":0,"verdict":"unsupported","quotes":[],"facts":[]}]}`), nil
		case 5:
			last := req.Messages[len(req.Messages)-1]
			if len(req.Tools) < 2 || last.ToolCallID != "d" || !strings.Contains(last.Content, "unsupported") || !strings.Contains(exchangeText(req), "当事人可以申请调解") {
				t.Fatal("lost evidence or review feedback")
			}
			return invoke("new", submitAnswer, `{"issues":[{"status":"answered","text":"可以申请调解。","citation_ids":["a"]}]}`), nil
		case 6:
			if strings.Contains(req.Messages[1].Content, "未读干扰") {
				t.Fatal("unread source in review")
			}
			return invoke("check", "review_issues", `{"checks":[{"index":0,"verdict":"rule","quotes":[{"id":"a","quote":"可以申请调解"}],"facts":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	var visible string
	var tokens int
	stream := NewEmitter("recovery", func(_ int64, p Part) {
		switch p.Type {
		case PartTextReset:
			visible = ""
		case PartTextDelta:
			visible += p.Delta
		case PartFinish:
			tokens = p.Tokens
		}
	})
	r, code := New(model, source, agent.DefaultLimits(), nil).WithApplicabilityReview().RunWithEvents(t.Context(), Input{Message: "房东不退租房押金，怎么办？"}, nil, stream)
	if code != status.OK || r.Status != status.Answered || len(r.Citations) != 1 || r.Citations[0].ID != "a" || visible != "可以申请调解。" || tokens != 6*64 {
		t.Fatal(calls, r, visible, tokens)
	}
}
