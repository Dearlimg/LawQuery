package corpus

import (
	"context"
	"log/slog"
	"time"
)

// Reranker returns a validated permutation of all input positions.
type Reranker interface {
	Rank(context.Context, string, []string) ([]int, error)
}

// WithReranker configures the repository before it starts serving requests.
func (r *Repository) WithReranker(ranker Reranker) *Repository {
	r.ranker = ranker
	return r
}

func (r *Repository) rankCandidates(ctx context.Context, keyword string, lists ...[]Citation) ([]Citation, error) {
	pool, lanes := fusionPool(keyword, lists...)
	if r.ranker != nil && len(pool) > 1 {
		start := time.Now()
		hits, err := rerankPool(ctx, r.ranker, keyword, pool)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		slog.InfoContext(ctx, "retrieval", "stage", "rerank", "duration_ms", time.Since(start).Milliseconds(),
			"candidates", len(pool), "fallback", err != nil)
		if err == nil {
			return hits, nil
		}
	}
	return adaptive(keyword, pool, lanes), nil
}

func rerankPool(ctx context.Context, ranker Reranker, keyword string, pool []Citation) ([]Citation, error) {
	docs := make([]string, len(pool))
	for i, c := range pool {
		docs[i] = c.Title + " " + c.Article + "\n" + c.Excerpt
	}
	order, err := ranker.Rank(ctx, keyword, docs)
	if err != nil {
		return nil, err
	}
	hits := make([]Citation, min(len(order), MaxSearchResults))
	for i := range hits {
		hits[i] = pool[order[i]]
	}
	return hits, nil
}
