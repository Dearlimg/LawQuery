package config

import (
	"errors"
	"time"

	"LawQuery/pkg/rerank"
)

const defaultRerankTimeout = 1500 * time.Millisecond
const maxRerankTimeout = 5 * time.Second

// LoadReranker uses the existing Beijing DashScope key only on explicit opt-in.
func LoadReranker() (*rerank.Client, error) {
	switch value("RERANK_ENABLED", "false") {
	case "false":
		return nil, nil
	case "true":
	default:
		return nil, errors.New("RERANK_ENABLED must be true or false")
	}
	key := value("RERANK_API_KEY", "")
	if key == "" && value("EMBEDDING_URL", defaultEmbeddingURL) == defaultEmbeddingURL {
		key = value("EMBEDDING_API_KEY", "")
	}
	if key == "" {
		return nil, errors.New("missing rerank key")
	}
	timeout, err := time.ParseDuration(value("RERANK_TIMEOUT", defaultRerankTimeout.String()))
	if err != nil || timeout <= 0 || timeout > maxRerankTimeout {
		return nil, errors.New("invalid RERANK_TIMEOUT")
	}
	return rerank.New(key, value("RERANK_MODEL", "qwen3-rerank"), timeout), nil
}
