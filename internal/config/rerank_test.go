package config

import "testing"

func TestRerankerOptIn(t *testing.T) {
	t.Setenv("RERANK_ENABLED", "")
	t.Setenv("RERANK_TIMEOUT", "")
	t.Setenv("RERANK_API_KEY", "")
	t.Setenv("EMBEDDING_API_KEY", "existing")
	t.Setenv("EMBEDDING_URL", defaultEmbeddingURL)
	if c, err := LoadReranker(); c != nil || err != nil {
		t.Fatal("expected disabled")
	}
	t.Setenv("RERANK_ENABLED", "true")
	if c, err := LoadReranker(); c == nil || err != nil {
		t.Fatal("expected shared key")
	}
	t.Setenv("EMBEDDING_URL", "https://other.invalid")
	if _, err := LoadReranker(); err == nil {
		t.Fatal("reused another provider key")
	}
	t.Setenv("RERANK_API_KEY", "separate")
	t.Setenv("RERANK_TIMEOUT", "6s")
	if _, err := LoadReranker(); err == nil {
		t.Fatal("unbounded timeout")
	}
}
