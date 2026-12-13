//go:build live

package consultation

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"LawQuery/internal/config"
	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/deepseek"
	"LawQuery/pkg/embedding"
	"LawQuery/pkg/officialweb"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Evaluation metrics only. Never used to edit the agent's response.
var (
	charge   = regexp.MustCompile("收费|免费|收取|交费|出钱|缴费|费用|付费|交纳|缴纳|受理费|申请费|花钱")
	parallel = regexp.MustCompile("可.{0,10}(并行|同时进行|同时使用|同时申请)")
)

// This opt-in test reads the active snapshot and calls the configured model APIs.
func TestLiveWageJourney(t *testing.T) {
	if os.Getenv("LAWQUERY_LIVE_JOURNEY") != "1" {
		t.Skip("explicit opt-in required")
	}
	cfg, err := config.LoadDatabases()
	if err != nil {
		t.Fatal(err)
	}
	my, err := sql.Open("mysql", cfg.MySQLDSN(false))
	if err != nil {
		t.Fatal("mysql config")
	}
	defer my.Close()
	pg, err := sql.Open("pgx", cfg.PostgresURL())
	if err != nil {
		t.Fatal("postgres config")
	}
	defer pg.Close()
	profile, key, timeout, err := config.LoadEmbedding()
	if err != nil {
		t.Fatal(err)
	}
	store := corpus.NewWithSemantic(my, pg, embedding.New(profile, key, timeout), profile)
	snap, err := store.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	links, err := store.Find(t.Context(), snap, corpus.Query{Keyword: "劳动仲裁费用"})
	if err != nil || len(links) == 0 || links[0].Article != "53" {
		t.Fatalf("hybrid retrieval failed: %v, hits %d", err, len(links))
	}
	t.Log("cold search", time.Since(start))
	if probes := os.Getenv("LAWQUERY_LIVE_PROBES"); probes != "" {
		measureHybrid(t, store, snap, probes)
	}
	model, err := config.LoadDeepSeek()
	if err != nil {
		t.Fatal(err)
	}
	limits := agent.DefaultLimits()
	limits.Timeout = model.Timeout
	svc := New(deepseek.New(model.URL, model.APIKey, model.Model, model.Timeout), store, limits, slog.Default()).WithApplicabilityReview().WithWeb(officialweb.New(os.Getenv("BRAVE_SEARCH_API_KEY")))
	var history []Turn
	for n, q := range wageJourney {
		result, code := svc.Run(t.Context(), Input{Message: q}, history)
		t.Log(q, code, result.StopReason, result.Issues, "web", len(result.WebReferences))
		if code != status.OK || result.StopReason != status.Completed {
			t.Errorf("incomplete turn: %s", q)
		}
		var answer string
		for _, i := range result.Issues {
			answer += i.Text
		}
		has := func(article string) bool {
			for _, c := range result.Citations {
				if c.Title == mediationLaw && c.Article == article {
					return true
				}
			}
			return false
		}
		switch n {
		case 0:
			if len(result.Citations) == 0 || parallel.MatchString(answer) {
				t.Error("missing wage guidance or unsafe concurrency")
			}
		case 1:
			if !has("53") || !includes(answer, "不收费", "免费", "不用") || includes(answer, "申请书副本", "自行支出法律未规定") {
				t.Error("missing arbitration fee evidence")
			}
		case 2:
			if !has("43") || charge.MatchString(answer) {
				t.Error("missing adjudication deadline or stale fees")
			}
		case 3:
			if !strings.Contains(answer, "区县") || charge.MatchString(answer) || !has("21") {
				t.Error("missing work location question or stale fees")
			}
		}
		history = append(history, Turn{Message: q, Result: result})
	}
}

func measureHybrid(t *testing.T, store *corpus.Repository, snap corpus.Snapshot, path string) {
	t.Helper()
	titles := map[string]string{"cn-civil-code": "中华人民共和国民法典", "cn-labor-contract-law": "中华人民共和国劳动合同法", "cn-labor-dispute-arbitration-law": mediationLaw}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	sc := bufio.NewScanner(file)
	var top1, top5, total int
	for sc.Scan() {
		var q struct{ Question, On, Target string }
		if err := json.Unmarshal(sc.Bytes(), &q); err != nil {
			t.Fatal(err)
		}
		key, version, _ := strings.Cut(q.Target, "@")
		_, article, _ := strings.Cut(version, "#")
		hits, err := store.Find(t.Context(), snap, corpus.Query{Keyword: q.Question, ApplicableDate: q.On})
		if err != nil {
			t.Fatal(err)
		}
		total++
		rank := 0
		for i, hit := range hits {
			if hit.Article == article && hit.Title == titles[key] {
				rank = i + 1
				if i == 0 {
					top1++
				}
				top5++
				break
			}
		}
		t.Log("hybrid", total, rank)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	t.Log("Top1", top1, "Top5", top5, "Total", total)
	if total != 25 || top5 < 24 {
		t.Error("hybrid regression")
	}
}
