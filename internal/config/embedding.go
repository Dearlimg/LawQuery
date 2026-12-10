package config

import (
	"errors"
	"time"

	"LawQuery/pkg/embedding"
)

const (
	defaultEmbeddingURL     = "https://dashscope.aliyuncs.com/api/v1/services/embeddings/text-embedding/text-embedding"
	defaultEmbeddingModel   = "text-embedding-v4"
	defaultEmbeddingTimeout = 15 * time.Second
	maxEmbeddingTimeout     = time.Minute
)

var ErrEmbeddingKeyMissing = errors.New("EMBEDDING_API_KEY is required for embedding")

func LoadEmbedding() (embedding.Profile, string, time.Duration, error) {
	key := value("EMBEDDING_API_KEY", "")
	if key == "" {
		return embedding.Profile{}, "", 0, ErrEmbeddingKeyMissing
	}
	profile := embedding.Profile{
		Endpoint:   value("EMBEDDING_URL", defaultEmbeddingURL),
		Model:      value("EMBEDDING_MODEL", defaultEmbeddingModel),
		Dimensions: embedding.Dimensions,
	}
	if err := profile.Validate(); err != nil {
		return embedding.Profile{}, "", 0, err
	}
	timeout, err := time.ParseDuration(value("EMBEDDING_TIMEOUT", defaultEmbeddingTimeout.String()))
	if err != nil || timeout <= 0 || timeout > maxEmbeddingTimeout {
		return embedding.Profile{}, "", 0, errors.New("EMBEDDING_TIMEOUT must be positive and at most 1m")
	}
	return profile, key, timeout, nil
}
