package consultation

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestWageFollowupsAndMixedEvidence(t *testing.T) {
	history := []Turn{}
	for _, question := range []string{"公司拖欠工资，我可以怎么处理？", "我需要准备什么材料吗", "身份证要带吗"} {
		if got := consultationTopics(question, history); !slices.Equal(got, []string{"labor"}) {
			t.Fatalf("%s routed to %v", question, got)
		}
		history = append(history, Turn{Message: question, Result: Result{Route: RouteAgent}})
	}
	if got := consultationTopics("房东不退押金", history); !slices.Equal(got, []string{"rental"}) {
		t.Fatalf("topic change routed to %v", got)
	}
	source := &corpusFixture{found: []corpus.Citation{
		{ID: "pay", Topic: "labor", DocumentType: corpus.DocumentStatute, Excerpt: "支付劳动报酬"},
		{ID: "harm", Topic: "injury", DocumentType: corpus.DocumentStatute, Excerpt: "伤情鉴定"},
	}}
	const wages = `{"topic":"labor","status":"answered","text":"补发工资","citation_ids":["pay"]}`
	const injury = `{"topic":"injury","status":"answered","text":"伤情鉴定","citation_ids":["harm"]}`
	var calls int
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			return invoke("search", searchStatutes, `{"query":"讨薪被殴打"}`), nil
		case 2:
			read := invoke("pay", getEvidence, `{"id":"pay"}`)
			second := invoke("harm", getEvidence, `{"id":"harm"}`)
			read.Message.ToolCalls = append(read.Message.ToolCalls, second.Message.ToolCalls...)
			return read, nil
		case 3:
			wrong := strings.Replace(injury, "harm", "pay", 1)
			return invoke("bad", submitAnswer, `{"issues":[`+wrong+","+wages+`]}`), nil
		default:
			reply := req.Messages[len(req.Messages)-1]
			if !strings.Contains(reply.Content, string(status.InvalidCitation)) || !strings.Contains(reply.Content, "主题不符") {
				t.Fatalf("cross-topic citation accepted or misclassified: %+v", reply)
			}
			return invoke("fixed", submitAnswer, `{"issues":[`+injury+","+wages+`]}`), nil
		}
	})
	input := Input{Message: "如果我要工资被老板打了怎么办"}
	result, code := New(model, source, agent.DefaultLimits(), nil).Run(t.Context(), input, history)
	if code != status.OK || calls != 4 || len(result.Issues) != 2 || result.Issues[0].Topic != "injury" ||
		len(result.Citations) != 2 || !strings.Contains(result.SafetyNotice, "110") {
		t.Fatalf("unexpected mixed answer: %+v, code %s, calls %d", result, code, calls)
	}
}

func TestIdentityFollowupExcludesWageEvidence(t *testing.T) {
	history := []Turn{{Message: "公司欠薪", Result: Result{Route: RouteAgent}}}
	source := &corpusFixture{found: []corpus.Citation{
		{ID: "wage", Topic: "labor", Excerpt: "及时足额支付劳动报酬"},
		{ID: "identity", Topic: "labor", Excerpt: "身份证件号码"},
	}}
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == agent.RoleUser {
			return invoke("search", searchStatutes, `{"query":"申请材料"}`), nil
		}
		var hits []candidate
		if json.Unmarshal([]byte(last.Content), &hits) != nil || len(hits) != 1 || hits[0].ID != "identity" {
			t.Fatalf("identity candidates: %s", last.Content)
		}
		return invoke("finish", submitAnswer, `{"issues":[{"status":"insufficient_evidence","text":"","citation_ids":[]}]}`), nil
	})
	result, _ := New(model, source, agent.DefaultLimits(), nil).Run(t.Context(), Input{Message: "身份证要带吗"}, history)
	if !slices.Equal(source.query.Topics, []string{"labor"}) || result.Status != status.InsufficientEvidence {
		t.Fatalf("unexpected identity result: %+v / %+v", source.query, result)
	}
}

func TestMixedAnswerRequiresBothTopicsEvenWithoutEvidence(t *testing.T) {
	state := newRunState(nil, corpus.Snapshot{})
	state.topics = []string{"labor", "injury"}
	omitted := json.RawMessage(`{"issues":[{"status":"insufficient_evidence","topic":"labor","citation_ids":[]}]}`)
	if _, err := state.submit(t.Context(), omitted); err == nil {
		t.Fatal("accepted omitted injury issue")
	}
	result, err := state.submit(t.Context(), json.RawMessage(`{"issues":[
		{"status":"insufficient_evidence","topic":"injury","citation_ids":["unrelated"]},
		{"status":"insufficient_evidence","topic":"labor","citation_ids":[]}
	]}`))
	if err != nil || strings.Contains(string(result), "unrelated") {
		t.Fatalf("unsupported citations survived: %s %v", result, err)
	}
}

func TestSafetyNoticeSurvivesUnavailableCorpus(t *testing.T) {
	model := modelFunc(func(context.Context, agent.Request) (agent.Response, error) {
		t.Fatal("model should not run without a corpus")
		return agent.Response{}, nil
	})
	var notice string
	emit := NewEmitter("fixture", func(_ int64, part Part) {
		if part.Type == PartStatus && part.Stage == "safety" {
			notice = part.Label
		}
	})
	service := New(model, nil, agent.DefaultLimits(), nil)
	result, code := service.RunWithEvents(t.Context(), Input{Message: "讨薪被老板打了怎么办"}, nil, emit)
	if code != status.CorpusUnavailable || result.SafetyNotice != notice || !strings.Contains(notice, "110") {
		t.Fatalf("missing safety guidance: %+v / %q", result, notice)
	}
}
