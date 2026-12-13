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
	"LawQuery/pkg/officialweb"
)

const mediationLaw = "中华人民共和国劳动争议调解仲裁法"

var wageJourney = []string{"公司拖欠工资，我可以怎么处理？", "这个过程需要我出钱吗", "一般需要打官司多久", "我是陕西人，我应该联系哪个部门"}

func TestWageJourney(t *testing.T) {
	var history []Turn
	for _, q := range wageJourney {
		if got := consultationTopics(q, history); !slices.Equal(got, []string{"labor"}) {
			t.Fatal(got)
		}
		history = append(history, Turn{Message: q, Result: Result{Route: RouteAgent}})
	}
	if got := consultationTopics("法定继承顺序", history); !slices.Equal(got, []string{"inheritance"}) {
		t.Fatal(got)
	}
	if got := consultationTopics("离婚后抚养权归谁", history); !slices.Equal(got, []string{"family"}) {
		t.Fatal(got)
	}
}

func TestBatchAndClaimGuards(t *testing.T) {
	s := newRunState(nil, corpus.Snapshot{})
	s.question = wageJourney[1]

	s.byID["9"] = corpus.Citation{ID: "9", DocumentType: "statute", Excerpt: "可以向劳动行政部门投诉。"}
	s.byID["53"] = corpus.Citation{ID: "53", DocumentType: "statute", Excerpt: "劳动争议仲裁不收费。"}
	ctx := t.Context()
	if _, err := s.get(ctx, json.RawMessage(`{"ids":["9","missing"]}`)); err == nil || len(s.read) != 0 {
		t.Fatal("invalid batch")
	}
	docs, err := s.get(ctx, json.RawMessage(`{"ids":["9","53"]}`))
	if err != nil || len(s.read) != 0 {
		t.Fatal("read before success")
	}
	s.markRead(docs)
	result, err := s.submit(ctx, json.RawMessage(`{"issues":[
 {"status":"answered","text":"劳动仲裁不收费。","citation_ids":["53"]},
 {"status":"answered","text":"劳动监察投诉免费。","citation_ids":["9","53"]},
 {"status":"insufficient_evidence","gap":"court_fee","text":"胡编金额","citation_ids":[]} ]}`))
	if err != nil {
		t.Fatal(err)
	}
	text := string(result)
	if strings.Contains(text, "胡编") || !strings.Contains(text, "投诉免费") || !strings.Contains(text, "法院收费") || !strings.Contains(text, "仲裁不收费") {
		t.Fatal(text)
	}
	s.question = wageJourney[3]
	result, err = s.submit(ctx, json.RawMessage(`{"issues":[
 {"status":"answered","text":"可向劳动行政部门投诉。","citation_ids":["9"]},
 {"status":"answered","text":"仲裁免费。","citation_ids":["53"]}]}`))
	if err != nil || strings.Contains(string(result), "区县") || !strings.Contains(string(result), "免费") {
		t.Fatal(string(result), err)
	}
}

func TestWebSearchScope(t *testing.T) {
	s := newRunState(nil, corpus.Snapshot{})
	s.web = officialweb.New("")
	s.regionContext = locationContext(wageJourney[3], nil)
	if _, err := s.webSearch(t.Context(), json.RawMessage(`{"subject":"劳动监察投诉电话","region":"陕西"}`)); err == nil || s.webCalls > 0 {
		t.Fatal("inferred workplace")
	}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		if calls == 1 {
			if !slices.ContainsFunc(req.Tools, func(d agent.Definition) bool { return d.Name == "web_search" }) {
				t.Fatal("web tool missing")
			}
			return invoke("web", "web_search", `{"subject":"劳动仲裁办事指南","region":"全国"}`), nil
		}
		if !strings.Contains(req.Messages[len(req.Messages)-1].Content, "unavailable") {
			t.Fatal("expected unavailable")
		}
		return invoke("end", submitAnswer, `{"issues":[{"status":"insufficient_evidence","gap":"materials","text":"","citation_ids":[]}]}`), nil
	})
	result, code := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithWeb(s.web).Run(t.Context(), Input{Message: "劳动仲裁需要什么材料"}, nil)
	if code != status.OK || len(result.WebReferences) != 0 || result.Status != status.InsufficientEvidence {
		t.Fatalf("%+v", result)
	}
}
func TestExplicitClaimsAndReading(t *testing.T) {
	s := newRunState(nil, corpus.Snapshot{})

	s.question = wageJourney[1]
	s.byID["fee"] = corpus.Citation{ID: "fee", Title: mediationLaw, Article: "53", DocumentType: corpus.DocumentStatute, Excerpt: "第五十三条 劳动争议仲裁不收费。"}
	s.order = []string{"fee"}
	s.markExcerpts(json.RawMessage(`[{"id":"fee","excerpt":"伪造内容"}]`))
	if s.read["fee"] {
		t.Fatal("accepted unverified excerpt")
	}
	s.markExcerpts(json.RawMessage(`[{"id":"fee","excerpt":"第五十三条 劳动争议仲裁不收费。"}]`))
	if !s.read["fee"] {
		t.Fatal("discarded delivered excerpt")
	}
	raw, err := s.submit(t.Context(), json.RawMessage(`{"issues":[{"status":"needs_clarification","text":"你指的是哪项费用？","citation_ids":[]}]}`))
	if err == nil {
		t.Fatal("expected a chance to answer")
	}
	raw, err = s.submit(t.Context(), json.RawMessage(`{"issues":[{"status":"needs_clarification","text":"你指的是哪项费用？","citation_ids":[]}]}`))
	if err != nil || strings.Contains(string(raw), "不收费") {
		t.Fatal(string(raw), err)
	}
}
