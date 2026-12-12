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

var wageJourney = []string{"公司拖欠工资，我可以怎么处理？", "这个过程需要我出钱吗", "一般需要打官司多久", "我是陕西人，我应该联系哪个部门"}

func TestWageJourney(t *testing.T) {
	var history []Turn
	want := []string{"", "费用", "期限", "管辖"}
	for n, q := range wageJourney {
		st := newRunState(nil, corpus.Snapshot{})
		st.question = q
		st.topics = consultationTopics(q, history)
		if !slices.Equal(st.topics, []string{"labor"}) || st.focus() != want[n] {
			t.Fatalf("turn %d %v %s", n, st.topics, st.focus())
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
	s.topics = []string{"labor"}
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
	if strings.Contains(text, "胡编") || strings.Contains(text, "投诉免费") || !strings.Contains(text, "法院收费") || !strings.Contains(text, "仲裁不收费") {
		t.Fatal(text)
	}
	s.question = wageJourney[3]
	result, err = s.submit(ctx, json.RawMessage(`{"issues":[
 {"status":"answered","text":"可向劳动行政部门投诉。","citation_ids":["9"]},
 {"status":"answered","text":"仲裁免费。","citation_ids":["53"]}]}`))
	if err != nil || !strings.Contains(string(result), "区县") || strings.Contains(string(result), "免费") {
		t.Fatal(string(result), err)
	}
}

func TestUnsupportedDeadlines(t *testing.T) {
	evidence := []string{"劳动仲裁自受理之日起四十五日内结案，延长不超过十五日。"}
	for _, bad := range []string{"一审简易程序三个月", "仲裁通常一个半月左右", "三条路径可以并行使用", "仲裁十天内结束", "终局裁决和非终局裁决均逾期生效"} {
		if claimGap(bad, evidence) == "" {
			t.Error("accepted", bad)
		}
	}
	if claimGap("劳动仲裁自受理之日起45日内结案", evidence) != "" {
		t.Error("rejected supported deadline")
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
	s.topics = []string{"labor"}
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
	for _, v := range []struct {
		text string
		ok   bool
	}{
		{"依据第五十三条，劳动仲裁不收费。", true},
		{"依据第28条，劳动仲裁不收费。", false},
		{"依据第53条，劳动监察投诉免费。", false},
	} {
		if (s.unsupported(Issue{Text: v.text, CitationIDs: []string{"fee"}}) == "") != v.ok {
			t.Error(v.text)
		}
	}
	if gap := claimGap("按50%以上100%以下加付", []string{"百分之五十以上百分之一百以下"}); gap != "" {
		t.Fatal(gap)
	}
}
func TestFeeTurnPreservesVerifiedRuleOnly(t *testing.T) {
	s := newRunState(nil, corpus.Snapshot{})
	s.question = wageJourney[1]
	s.topics = []string{"labor"}
	doc := corpus.Citation{ID: "fee", Title: mediationLaw, Article: "53", DocumentType: "statute", Excerpt: "第五十三条 劳动争议仲裁不收费。"}
	s.byID[doc.ID] = doc
	s.order = []string{doc.ID}
	s.read[doc.ID] = true
	raw := json.RawMessage(`{"issues":[{"status":"answered","text":"仲裁不收费。提交申请书副本，邮寄费均由对方承担。","citation_ids":["fee"]}]}`)
	got, err := s.submit(t.Context(), raw)
	if err != nil || !strings.Contains(string(got), "劳动争议仲裁不收费") || !strings.Contains(string(got), `"fee"`) || strings.Contains(string(got), doc.Excerpt) || strings.Contains(string(got), "邮寄费") {
		t.Fatal(string(got), err)
	}
	if gap := claimGap("复印、邮寄等自行支出法律未规定由对方承担", []string{doc.Excerpt}); gap != "other_costs" {
		t.Error(gap)
	}
	s.question = "试用期多久"
	if s.processingTime() {
		t.Error("misclassified trial period")
	}
	s.question = wageJourney[2]
	if !s.processingTime() || s.missing("law") != s.missing("duration") {
		t.Error("missing duration label")
	}
}
