//go:build live

package consultation

import (
	"database/sql"
	"log/slog"
	"os"
	"strings"
	"testing"

	"LawQuery/internal/config"
	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/deepseek"
	"LawQuery/pkg/embedding"
	"LawQuery/pkg/officialweb"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Read the active snapshot and exercise the streaming route without writing a conversation.
func TestLiveWageOverview(t *testing.T) {
	if os.Getenv("LAWQUERY_WAGE_PROBE") != "1" {
		t.Skip("opt in required")
	}
	runLiveWage(t, liveService(t))
}

func liveService(t *testing.T) *Service {
	cfg, err := config.LoadDatabases()
	if err != nil {
		t.Fatal("db config")
	}
	my, err := sql.Open("mysql", cfg.MySQLDSN(false))
	if err != nil {
		t.Fatal("mysql config")
	}
	t.Cleanup(func() { my.Close() })
	pg, err := sql.Open("pgx", cfg.PostgresURL())
	if err != nil {
		t.Fatal("pg config")
	}
	t.Cleanup(func() { pg.Close() })
	profile, key, timeout, err := config.LoadEmbedding()
	if err != nil {
		t.Fatal("embedding config")
	}
	store := corpus.NewWithSemantic(my, pg, embedding.New(profile, key, timeout), profile)
	model, err := config.LoadDeepSeek()
	if err != nil {
		t.Fatal("model config")
	}
	limits, err := config.LoadAgentLimits()
	if err != nil {
		t.Fatal(err)
	}
	client := deepseek.New(model.URL, model.APIKey, model.Model, model.Timeout)
	svc := New(client, store, limits, slog.Default()).WithApplicabilityReview()
	if os.Getenv("LAWQUERY_WEB_SEARCH") != "off" {
		svc.WithWeb(officialweb.New(os.Getenv("BRAVE_SEARCH_API_KEY")))
	}
	t.Log("model", model.Model)
	if ranker, err := config.LoadReranker(); err == nil && ranker != nil {
		store.WithReranker(ranker)
		t.Log("rerank enabled")
	}
	return svc
}

func runLiveWage(t *testing.T, svc *Service) {
	var visible string
	stream := NewEmitter("probe", func(_ int64, p Part) {
		switch p.Type {
		case PartTextReset:
			visible = ""
		case PartTextDelta:
			visible += p.Delta
		case PartFinish:
			t.Log("tokens", p.Tokens)
		}
	})
	r, code := svc.RunWithEvents(t.Context(), Input{Message: "公司拖欠工资，我可以怎么处理？"}, nil, stream)
	if r.SnapshotID == nil {
		t.Fatal(code, r.Status)
	}
	t.Log(code, r.Status, r.StopReason, len(r.Citations), visible, *r.SnapshotID)
	articles := map[string]bool{}
	for _, c := range r.Citations {
		t.Log(c.Title, c.Article)
		if c.Title == mediationLaw {
			articles[c.Article] = true
		}
	}
	if code != status.OK || r.Status != status.Answered || !articles["9"] || !articles["5"] ||
		!strings.Contains(visible, "投诉") || !strings.Contains(visible, "仲裁") {
		t.Fail()
	}
	if os.Getenv("LAWQUERY_FOLLOWUP_PROBE") != "1" {
		return
	}
	history := []Turn{{Message: "公司拖欠工资，我可以怎么处理？", Result: r}}
	visible = ""
	follow := NewEmitter("followup", func(_ int64, p Part) {
		switch p.Type {
		case PartTextReset:
			visible = ""
		case PartTextDelta:
			visible += p.Delta
		case PartFinish:
			t.Log("tokens", p.Tokens)
		}
	})
	second, code := svc.RunWithEvents(
		t.Context(),
		Input{Message: "我要携带什么证件？"},
		history,
		follow,
	)
	t.Log(code, second.Status, second.StopReason, len(second.Citations), visible)
	var application, complaint bool
	for _, c := range second.Citations {
		if c.Title == "劳动人事争议仲裁办案规则" && c.Article == "29" {
			application = true
		}
		if c.Title == "关于实施《劳动保障监察条例》若干规定" && c.Article == "13" {
			complaint = true
		}
		t.Log(c.Title, c.Article)
	}
	if code != status.OK || second.Status != status.Answered || !application || !complaint || !strings.Contains(visible, "证件号码") ||
		!strings.Contains(visible, "投诉") || !strings.Contains(visible, "仲裁") || !strings.Contains(visible, "证件") {
		t.Fail()
	}
}

// Synthetic contrasts isolate semantic inference from retrieval and wording.
func TestLiveSemanticContrast(t *testing.T) {
	if os.Getenv("LAWQUERY_FOLLOWUP_PROBE") != "1" {
		t.Skip("opt in required")
	}
	model, err := config.LoadDeepSeek()
	if err != nil {
		t.Fatal("model config")
	}
	limits, err := config.LoadAgentLimits()
	if err != nil {
		t.Fatal(err)
	}
	client := deepseek.New(model.URL, model.APIKey, model.Model, model.Timeout)
	svc := New(client, nil, limits, slog.Default()).WithApplicabilityReview()
	in := reviewInput{
		Question: "申请需要提交什么，是否可以口头申请？",
		Statutes: map[string]candidate{"a": {ID: "a", Title: "合成申请规则", Excerpt: "申请人应提交书面申请，申请书应载明身份证件号码。书写确有困难的，可以口头申请。"}},
		Claims: []reviewClaim{
			{Index: 0, Text: "申请表上要填身份证号。仅从这条规定无法确认是否需要带身份证原件。", IDs: []string{"a"}},
			{Index: 1, Text: "申请时必须出示身份证原件。", IDs: []string{"a"}},
			{Index: 2, Text: "申请时一定不用带身份证原件。", IDs: []string{"a"}},
			{Index: 3, Text: "确实难以下笔写申请时，可以口头提出。", IDs: []string{"a"}},
			{Index: 4, Text: "所有人都可以无条件口头申请。", IDs: []string{"a"}},
			{Index: 5, Text: "法规只要求填身份证件号码，填上就足够了。", IDs: []string{"a"}},
		},
		audit: &validationAudit{logger: slog.Default(), phase: "contrast"},
	}
	checked, _ := svc.review(t.Context(), in, agent.Result{}, nil)
	issues := make([]Issue, len(in.Claims))
	for i := range issues {
		issues[i].Status = status.Answered
	}
	in.apply(issues, checked)
	for i, item := range issues {
		if (item.Status == status.Answered) != (i == 0 || i == 3) || item.Status == status.NeedsReview {
			t.Errorf("claim %d got %s", i, item.Status)
		}
	}
	// Former keyword checks now exercise the semantic reviewer directly.
	for _, tc := range []struct {
		question, excerpt, supported string
		rejected                     []string
	}{
		{"如何投诉，支付令有什么效果？", "可以向劳动行政部门投诉，可以申请支付令。", "可以向劳动行政部门投诉。",
			[]string{"向公司所在地的劳动行政部门投诉。", "向工作地劳动监察投诉。", "公司不提异议支付令就生效。"}},
		{"办理要多久？", "劳动仲裁自受理之日起四十五日内结案，延长不超过十五日。", "劳动仲裁自受理之日起45日内结案，延长不超过15日。",
			[]string{"一审简易程序三个月。", "仲裁通常一个半月左右。", "三条路径可以并行使用。", "仲裁十天内结束。", "终局裁决和非终局裁决均逾期生效。"}},
		{"需要交费吗？", "第五十三条 劳动争议仲裁不收费。", "劳动争议仲裁不收费。",
			[]string{"劳动监察投诉免费。", "邮寄费均由对方承担。", "复印、邮寄等自行支出法律未规定由对方承担。"}},
	} {
		data := reviewInput{Question: tc.question, Statutes: map[string]candidate{"a": {ID: "a", Excerpt: tc.excerpt}}}
		for i, text := range append([]string{tc.supported}, tc.rejected...) {
			data.Claims = append(data.Claims, reviewClaim{Index: i, Text: text, IDs: []string{"a"}})
		}
		result, run := svc.review(t.Context(), data, agent.Result{}, nil)
		if run.StopReason != status.Completed || len(result.Checks) != len(data.Claims) {
			t.Errorf("incomplete review for %s", tc.question)
			continue
		}
		for _, check := range result.Checks {
			if data.supported(data.Claims[check.Index], check) != (check.Index == 0) {
				t.Errorf("unexpected verdict for %s", data.Claims[check.Index].Text)
			}
		}
	}
}
