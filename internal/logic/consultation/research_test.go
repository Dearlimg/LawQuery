package consultation

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/officialweb"
)

func TestLiveCaseLeads(t *testing.T) {
	if os.Getenv("LAWQUERY_WEB_LIVE") != "1" {
		t.Skip("opt in")
	}
	s := newRunState(nil, corpus.Snapshot{})
	s.web = officialweb.New("")
	s.anchors = map[string]string{}
	links := corpus.CaseLinks("工资 劳动报酬 奖金")
	if len(links) < 4 {
		t.Fatal(links)
	}
	for _, link := range links {
		hit := s.addPage(officialweb.Reference{Title: link.Title, URL: link.URL})
		s.anchors[hit.ID] = hit.Title
		args, _ := json.Marshal(map[string]string{"id": hit.ID})
		raw, err := s.readPage(t.Context(), args)
		var part pagePart
		if err != nil || json.Unmarshal(raw, &part) != nil || !strings.Contains(part.Excerpt, link.Title) {
			t.Errorf("missing case %s: %v %s", link.Title, err, shortReport(string(raw)))
		}
		t.Log(link.Title, part.ID, len([]rune(part.Excerpt)))
	}
}

type fakeWeb struct {
	hits []officialweb.Reference
}

func (fakeWeb) Configured() bool { return false }
func (fakeWeb) Search(context.Context, string, string) ([]officialweb.Reference, error) {
	panic("unexpected third-party search")
}
func (w fakeWeb) SearchPolicy(context.Context, string) ([]officialweb.Reference, error) {
	return w.hits, nil
}
func (w fakeWeb) SearchCourt(context.Context, string) ([]officialweb.Reference, error) {
	return w.hits, nil
}
func (fakeWeb) Read(context.Context, string) (officialweb.Reference, error) {
	return officialweb.Reference{Title: "公开案例", Excerpt: "法院判令支付剩余报酬。", Checked: "2026-12-16T00:00:00Z"}, nil
}

func TestReferenceRequiresReadAndQuote(t *testing.T) {
	s := newRunState(nil, corpus.Snapshot{})
	s.web = fakeWeb{}
	s.feedback = &answerFeedback{}
	s.addPage(officialweb.Reference{Title: "线索", URL: "https://www.court.gov.cn/example"})
	payload := json.RawMessage(`{"issues":[{"status":"guidance","text":"案例比较","citation_ids":[],"web_ids":["w1"]}]}`)
	part, err := s.readPage(t.Context(), json.RawMessage(`{"id":"w1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.submit(t.Context(), payload); err == nil {
		t.Fatal("accepted undelivered webpage")
	}
	s.markPage(part)
	if _, err := s.submit(t.Context(), payload); err != nil {
		t.Fatal(err)
	}
	input := s.reviewData(matterState{}, s.feedback.pending)
	check := judgment{Verdict: "reference", Quotes: []passageQuote{{ID: "w1", Quote: "虚构判决"}}}
	if input.supported(input.Claims[0], check) {
		t.Fatal("accepted invented quote")
	}
	check.Quotes[0].Quote = "支付剩余报酬"
	check.Verdict = "rule"
	if input.supported(input.Claims[0], check) {
		t.Fatal("webpage accepted as statute")
	}
}

func TestResearchUsesOnlyDeliveredSources(t *testing.T) {
	web := fakeWeb{hits: []officialweb.Reference{{Title: "某案", URL: "https://www.court.gov.cn/example"}}}
	calls := 0
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		last := req.Messages[len(req.Messages)-1].Content
		switch calls {
		case 1:
			return invoke("search", "web_search", `{"query":"争议 自选检索词"}`), nil
		case 2:
			if !strings.Contains(last, "w1") || strings.Contains(last, "判令") {
				t.Fatal(last)
			}
			return invoke("read", openPage, `{"id":"w1"}`), nil
		case 3:
			if !strings.Contains(last, "判令") {
				t.Fatal(last)
			}
			return invoke("answer", submitAnswer, `{"issues":[{"status":"guidance","text":"该案判令支付剩余报酬。","web_ids":["w1"],"citation_ids":[]}]}`), nil
		case 4:
			if !strings.Contains(last, "法院判令") || !strings.Contains(last, `"reference":true`) {
				t.Fatal(last)
			}
			return invoke("check", "review_issues", `{"checks":[{"index":0,"verdict":"reference","quotes":[{"id":"w1","quote":"判令支付剩余报酬"}],"facts":[]}]}`), nil
		}
		t.Fatal(calls)
		return agent.Response{}, nil
	})
	svc := New(model, &corpusFixture{}, agent.DefaultLimits(), nil).WithApplicabilityReview().WithWeb(web)
	r, code := svc.Run(t.Context(), Input{Message: "有没有类似案例？"}, nil)
	if code != status.OK || r.Status != status.Guidance || len(r.Citations) != 0 || len(r.WebReferences) != 1 || r.WebReferences[0].ID != "w1" {
		t.Fatal(r)
	}
	if safeQuery("欠薪 138 0013 8000") || safeQuery("a@example.com") {
		t.Fatal("private search")
	}
}
