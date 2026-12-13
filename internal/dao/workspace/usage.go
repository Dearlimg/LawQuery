package workspace

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/embedding"
)

type usageKey struct{}

func WithUsageScope(ctx context.Context, subject string) context.Context {
	return context.WithValue(ctx, usageKey{}, sha256.Sum256([]byte(subject)))
}

type Usage struct{ db *sql.DB }

func NewUsage(db *sql.DB) *Usage { return &Usage{db: db} }

func (u *Usage) reserve(ctx context.Context, metric string, units, personalLimit, globalLimit int) ([]byte, error) {
	scope, ok := ctx.Value(usageKey{}).([32]byte)
	deadline, timed := ctx.Deadline()
	if !ok || !timed || units <= 0 {
		return nil, errors.New("invalid usage reservation")
	}
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var epoch []byte
	var gate string
	err = tx.QueryRowContext(ctx, "SELECT epoch, status FROM quota_control WHERE singleton_id = 1 FOR UPDATE").Scan(&epoch, &gate)
	if err != nil {
		return nil, err
	}
	if gate != "open" {
		return nil, errors.New("model quota is closed")
	}

	// A crashed worker leaves its full reservation charged as an estimate.
	if _, err := tx.ExecContext(ctx, `
UPDATE model_usage
SET status = 'estimated', charged_units = reserved_units, settled_at = UTC_TIMESTAMP(6)
WHERE status = 'reserved' AND reservation_deadline_at <= UTC_TIMESTAMP(6)`); err != nil {
		return nil, err
	}

	var period string
	if err := tx.QueryRowContext(ctx, "SELECT DATE_FORMAT(UTC_DATE(), '%Y-%m-%d')").Scan(&period); err != nil {
		return nil, err
	}
	var personal, global int
	err = tx.QueryRowContext(ctx, `
SELECT COALESCE(SUM(CASE WHEN scope_sha256 = ? THEN COALESCE(charged_units, reserved_units) ELSE 0 END), 0),
       COALESCE(SUM(COALESCE(charged_units, reserved_units)), 0)
FROM model_usage WHERE period_start = ? AND metric = ?`, scope[:], period, metric).Scan(&personal, &global)
	if err != nil {
		return nil, err
	}
	if units > personalLimit-personal || units > globalLimit-global {
		return nil, status.ErrQuotaExhausted
	}

	id := runBytes(ID())
	_, err = tx.ExecContext(ctx, `
INSERT INTO model_usage (call_id, scope_sha256, period_start, metric, quota_epoch, reserved_units, reservation_deadline_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`, id, scope[:], period, metric, epoch, units, deadline.UTC())
	if err != nil {
		return nil, err
	}
	return id, tx.Commit()
}

func (u *Usage) settle(ctx context.Context, id []byte, state string, units int) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, err := u.db.ExecContext(ctx, `
UPDATE model_usage SET status = ?, charged_units = ?, settled_at = UTC_TIMESTAMP(6)
WHERE call_id = ? AND (status = 'reserved' OR (status = 'estimated' AND ? IN ('actual', 'released')))
`, state, units, id, state)
	return err
}

type modelUsage interface {
	reserve(context.Context, string, int, int, int) ([]byte, error)
	settle(context.Context, []byte, string, int) error
}

type meteredModel struct {
	usage modelUsage
	model agent.Model
}

type meteredStreamingModel struct {
	meteredModel
	streaming agent.StreamingModel
}

// MeterModel preserves the provider's optional streaming capability.
func (u *Usage) MeterModel(model agent.Model) agent.Model {
	return meterModel(u, model)
}

func meterModel(usage modelUsage, model agent.Model) agent.Model {
	metered := meteredModel{usage: usage, model: model}
	if streaming, ok := model.(agent.StreamingModel); ok {
		return meteredStreamingModel{meteredModel: metered, streaming: streaming}
	}
	return metered
}

func (m meteredModel) Complete(ctx context.Context, request agent.Request) (agent.Response, error) {
	return m.call(ctx, request, m.model.Complete)
}

func (m meteredStreamingModel) Stream(ctx context.Context, request agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
	return m.call(ctx, request, func(ctx context.Context, request agent.Request) (agent.Response, error) {
		return m.streaming.Stream(ctx, request, emit)
	})
}

func (m meteredModel) call(ctx context.Context, request agent.Request, invoke func(context.Context, agent.Request) (agent.Response, error)) (agent.Response, error) {
	units := agent.EstimateRequest(request)
	id, err := m.usage.reserve(ctx, "chat_tokens", units, 256000, 8000000)
	if err != nil {
		return agent.Response{}, errors.Join(err, agent.ErrModelAccounting)
	}
	if err := ctx.Err(); err != nil {
		return agent.Response{}, errors.Join(err, m.usage.settle(ctx, id, "released", 0))
	}
	response, err := invoke(ctx, request)
	state := "estimated"
	if response.TotalTokens > 0 {
		state, units = "actual", response.TotalTokens
	}
	if settleErr := m.usage.settle(ctx, id, state, units); settleErr != nil {
		err = errors.Join(err, agent.ErrModelAccounting, settleErr)
	}
	return response, err
}

type MeteredEmbedder struct {
	Usage    *Usage
	Embedder interface {
		Embed(context.Context, string, embedding.Kind) ([]float32, error)
	}
}

func (m MeteredEmbedder) Embed(ctx context.Context, input string, kind embedding.Kind) ([]float32, error) {
	return meteredRetrieval(ctx, m.Usage, "embedding_calls", func() ([]float32, error) {
		return m.Embedder.Embed(ctx, input, kind)
	})
}

type meteredReranker struct {
	usage  modelUsage
	ranker corpus.Reranker
}

func (u *Usage) MeterReranker(ranker corpus.Reranker) corpus.Reranker {
	return meteredReranker{usage: u, ranker: ranker}
}

func (m meteredReranker) Rank(ctx context.Context, query string, docs []string) ([]int, error) {
	return meteredRetrieval(ctx, m.usage, "rerank_calls", func() ([]int, error) {
		return m.ranker.Rank(ctx, query, docs)
	})
}

// Each retrieval provider has an independent daily allowance.
func meteredRetrieval[T any](ctx context.Context, usage modelUsage, metric string, invoke func() ([]T, error)) ([]T, error) {
	const personalLimit, globalLimit = 200, 10000
	id, err := usage.reserve(ctx, metric, 1, personalLimit, globalLimit)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, usage.settle(ctx, id, "released", 0))
	}
	result, err := invoke()
	state := "actual"
	if err != nil {
		state = "estimated"
	}
	return result, errors.Join(err, usage.settle(ctx, id, state, 1))
}
