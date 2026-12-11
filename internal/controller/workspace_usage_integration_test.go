package controller

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/dao/workspace"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
	"LawQuery/pkg/embedding"
	"github.com/redis/go-redis/v9"
)

type m3ModelFunc func(context.Context, agent.Request) (agent.Response, error)

func (f m3ModelFunc) Complete(ctx context.Context, request agent.Request) (agent.Response, error) {
	return f(ctx, request)
}

type m3EmbedFunc func(context.Context, string, embedding.Kind) ([]float32, error)

func (f m3EmbedFunc) Embed(ctx context.Context, text string, kind embedding.Kind) ([]float32, error) {
	return f(ctx, text, kind)
}

type m3ExactCorpus struct{}

func (m3ExactCorpus) Active(context.Context) (corpus.Snapshot, error) {
	return corpus.Snapshot{ID: "synthetic", VerifiedOn: "2026-12-10"}, nil
}

func (m3ExactCorpus) Find(_ context.Context, _ corpus.Snapshot, query corpus.Query) ([]corpus.Citation, error) {
	if query.StatuteName != "合成验收条例" || query.Article != "第一条" {
		return nil, errors.New("unexpected retrieval query")
	}
	return []corpus.Citation{{ID: "m3-source", Title: query.StatuteName, Excerpt: "合成资料原文", DocumentType: corpus.DocumentStatute}}, nil
}

func TestM3UsageLedgerIntegration(t *testing.T) {
	db, client, cache := m3Dependencies(t)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	usage := workspace.NewUsage(db)
	subject := "usage:" + workspace.ID()
	scope := sha256.Sum256([]byte(subject))
	callCtx := workspace.WithUsageScope(ctx, subject)
	t.Cleanup(func() {
		if _, err := db.Exec("DELETE FROM model_usage WHERE scope_sha256=?", scope[:]); err != nil {
			t.Error(err)
		}
	})
	assertReserved := func(ctx context.Context, metric string, units int) error {
		var stored int
		err := db.QueryRowContext(ctx, `
SELECT reserved_units FROM model_usage WHERE scope_sha256=? AND metric=? AND status='reserved'`, scope[:], metric).Scan(&stored)
		if err != nil {
			return err
		}
		if stored != units {
			return fmt.Errorf("wrong reservation for %s: %d vs %d", metric, stored, units)
		}
		return nil
	}
	assertCharged := func(scope [32]byte, metric, state string, units int) {
		t.Helper()
		var count, charged int
		err := db.QueryRowContext(ctx, `
SELECT COUNT(*), COALESCE(SUM(charged_units),0) FROM model_usage
WHERE scope_sha256=? AND metric=? AND status=?`, scope[:], metric, state).Scan(&count, &charged)
		if err != nil || count != 1 || charged != units {
			t.Fatalf("%s %s: got %d rows with %d units, want a single row with %d units: %v", metric, state, count, charged, units, err)
		}
	}

	request := agent.Request{Messages: []agent.Message{{Role: agent.RoleUser, Content: "合成账本测试"}}, MaxOutput: 64}
	predicted := agent.EstimateRequest(request)
	reported := 17
	model := usage.MeterModel(m3ModelFunc(
		func(ctx context.Context, _ agent.Request) (agent.Response, error) {
			if err := assertReserved(ctx, "chat_tokens", predicted); err != nil {
				return agent.Response{}, err
			}
			if reported > 0 {
				// Another caller can charge the estimate while this call is finishing.
				_, err := db.ExecContext(ctx, `UPDATE model_usage SET status='estimated',
charged_units=reserved_units, settled_at=UTC_TIMESTAMP(6) WHERE scope_sha256=? AND status='reserved'`, scope[:])
				return agent.Response{TotalTokens: reported}, err
			}
			return agent.Response{}, nil
		},
	))
	if _, err := model.Complete(callCtx, request); err != nil {
		t.Fatal(err)
	}
	assertCharged(scope, "chat_tokens", "actual", reported)
	reported = 0
	if _, err := model.Complete(callCtx, request); err != nil {
		t.Fatal(err)
	}
	assertCharged(scope, "chat_tokens", "estimated", predicted)

	embeddingFailure := errors.New("fixture transport error after dispatch")
	embedder := workspace.MeteredEmbedder{Usage: usage, Embedder: m3EmbedFunc(
		func(ctx context.Context, text string, _ embedding.Kind) ([]float32, error) {
			if err := assertReserved(ctx, "embedding_calls", 1); err != nil {
				return nil, err
			}
			if text == "failure" {
				return nil, embeddingFailure
			}
			return make([]float32, embedding.Dimensions), nil
		},
	)}
	if _, err := embedder.Embed(callCtx, "success", embedding.Query); err != nil {
		t.Fatal(err)
	}
	if _, err := embedder.Embed(callCtx, "failure", embedding.Query); !errors.Is(err, embeddingFailure) {
		t.Fatalf("embedding error was lost: %v", err)
	}
	beforeDispatch, stop := context.WithCancel(callCtx)
	stop()
	if _, err := embedder.Embed(beforeDispatch, "before", embedding.Query); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled context reached embedding dispatch: %v", err)
	}
	assertCharged(scope, "embedding_calls", "actual", 1)
	assertCharged(scope, "embedding_calls", "estimated", 1)

	fixture := consultFixture(consultation.New(model, m3ExactCorpus{}, agent.DefaultLimits(), nil).Run)
	server := m3Server(fixture, db, client, cache)
	t.Cleanup(server.Close)
	account := newM3Browser(server.URL)
	creds := map[string]string{"username": "quota_" + workspace.ID()[:12], "password": "example-long-password"}
	account.session(t, http.MethodGet, "session", "visitor", nil)
	account.call(t, http.MethodPost, "/api/v1/auth/register", "", creds, status.Created, nil)
	account.session(t, http.MethodPost, "login", "account", creds)
	var user int64
	if err := db.QueryRowContext(ctx, "SELECT id FROM users WHERE username_key=?", creds["username"]).Scan(&user); err != nil {
		t.Fatal(err)
	}
	scope = sha256.Sum256([]byte(workspace.NewAccount(db, cache).UserSubject(user)))
	accountScope := scope
	t.Cleanup(func() {
		if _, err := db.Exec("DELETE FROM model_usage WHERE scope_sha256=?", accountScope[:]); err != nil {
			t.Error(err)
		}
	})
	const exhausted = 256000
	if _, err := db.ExecContext(ctx, `
INSERT INTO model_usage (call_id, scope_sha256, period_start, metric, quota_epoch, status, reserved_units, charged_units,
                         reservation_deadline_at, settled_at)
SELECT RANDOM_BYTES(16), ?, UTC_DATE(), 'chat_tokens', epoch, 'actual', ?, ?, UTC_TIMESTAMP(6), UTC_TIMESTAMP(6)
FROM quota_control WHERE singleton_id=1`, accountScope[:], exhausted, exhausted); err != nil {
		t.Fatal(err)
	}
	question := consultation.Input{Message: "额度耗尽时仍可查原文吗"}
	account.call(t, http.MethodPost, consultationPath, "quota", question, status.QuotaExhausted, nil)
	account.call(t, http.MethodPost, consultationPath, "quota", question, status.QuotaExhausted, nil)
	assertCharged(accountScope, "chat_tokens", "actual", exhausted)

	// Fresh Redis state shares the same account and durable SQL quota ledger.
	options := *client.Options()
	options.DB = 12
	differentRedis := redis.NewClient(&options)
	t.Cleanup(func() { _ = differentRedis.Close() })
	newCache, err := workspace.NewCache(ctx, db, differentRedis)
	if err != nil {
		t.Fatal(err)
	}
	restarted := m3Server(fixture, db, differentRedis, newCache)
	t.Cleanup(restarted.Close)
	reconnected := newM3Browser(restarted.URL)
	reconnected.session(t, http.MethodGet, "session", "visitor", nil)
	reconnected.session(t, http.MethodPost, "login", "account", creds)
	reconnected.call(t, http.MethodPost, consultationPath, "new-key", question, status.QuotaExhausted, nil)
	var sourceResult consultation.Result
	reconnected.call(t, http.MethodPost, consultationPath, "exact-lookup", consultation.Input{
		Mode: consultation.RouteSource, StatuteName: "合成验收条例", Article: "第一条",
	}, status.OK, &sourceResult)
	if sourceResult.Status != status.SourceLookup || len(sourceResult.Citations) != 1 || sourceResult.Citations[0].Excerpt != "合成资料原文" {
		t.Fatalf("exact lookup failed after quota exhaustion: %+v", sourceResult)
	}
	assertCharged(accountScope, "chat_tokens", "actual", exhausted)
}
