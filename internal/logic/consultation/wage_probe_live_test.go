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
	cfg, err := config.LoadDatabases()
	if err != nil {
		t.Fatal("db config")
	}
	my, err := sql.Open("mysql", cfg.MySQLDSN(false))
	if err != nil {
		t.Fatal("mysql config")
	}
	defer my.Close()
	pg, err := sql.Open("pgx", cfg.PostgresURL())
	if err != nil {
		t.Fatal("pg config")
	}
	defer pg.Close()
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
	svc := New(client, store, limits, slog.Default()).WithApplicabilityReview().WithWeb(officialweb.New(os.Getenv("BRAVE_SEARCH_API_KEY")))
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
	t.Log(code, r.Status, r.StopReason, len(r.Citations), visible)
	articles := map[string]bool{}
	for _, c := range r.Citations {
		if c.Title == mediationLaw {
			articles[c.Article] = true
		}
	}
	if code != status.OK || r.Status != status.Answered || !articles["9"] || !articles["5"] ||
		!strings.Contains(visible, "投诉") || !strings.Contains(visible, "仲裁") {
		t.Fail()
	}
}
