package config

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLoadEmbeddingUsesDashScopeDefaults(t *testing.T) {
	t.Setenv("EMBEDDING_API_KEY", " fixture-key ")
	t.Setenv("EMBEDDING_URL", "")
	t.Setenv("EMBEDDING_MODEL", "")
	t.Setenv("EMBEDDING_TIMEOUT", "")
	profile, key, timeout, err := LoadEmbedding()
	if err != nil {
		t.Fatal(err)
	}
	const endpoint = "https://dashscope.aliyuncs.com/api/v1/services/embeddings/text-embedding/text-embedding"
	if profile.Endpoint != endpoint || profile.Model != "text-embedding-v4" || profile.Dimensions != 1024 ||
		key != "fixture-key" || timeout != 15*time.Second {
		t.Errorf("unexpected embedding defaults: profile=%+v, timeout=%v", profile, timeout)
	}
}

func TestLoadEmbeddingRejectsUnsafeEndpoint(t *testing.T) {
	t.Setenv("EMBEDDING_API_KEY", "fixture-key")
	t.Setenv("EMBEDDING_MODEL", "")
	t.Setenv("EMBEDDING_TIMEOUT", "")
	for _, endpoint := range []string{
		"http://example.com/embed",
		"https://user:fixture-key@example.com/embed",
		"https://example.com/embed?token=fixture-key",
		"https://example.com/embed#fixture-key",
	} {
		t.Setenv("EMBEDDING_URL", endpoint)
		if _, _, _, err := LoadEmbedding(); err == nil || strings.Contains(err.Error(), "fixture-key") {
			t.Errorf("expected safe configuration error, got %v", err)
		}
	}
}

func TestLoadEmbeddingMissingKey(t *testing.T) {
	t.Setenv("EMBEDDING_API_KEY", "")
	t.Setenv("EMBEDDING_URL", "")
	t.Setenv("EMBEDDING_MODEL", "")
	t.Setenv("EMBEDDING_TIMEOUT", "")
	if _, _, _, err := LoadEmbedding(); !errors.Is(err, ErrEmbeddingKeyMissing) {
		t.Fatalf("expected missing key error, got %v", err)
	}
}

func TestLoadEmbeddingValidatesTimeoutOverride(t *testing.T) {
	t.Setenv("EMBEDDING_API_KEY", "fixture-key")
	t.Setenv("EMBEDDING_URL", "https://workspace.cn-beijing.maas.aliyuncs.com/embed")
	t.Setenv("EMBEDDING_MODEL", "custom-embedding")
	t.Setenv("EMBEDDING_TIMEOUT", "7s")
	profile, _, timeout, err := LoadEmbedding()
	if err != nil {
		t.Fatal(err)
	}
	if timeout != 7*time.Second || profile.Model != "custom-embedding" ||
		profile.Endpoint != "https://workspace.cn-beijing.maas.aliyuncs.com/embed" {
		t.Errorf("overrides not applied: profile=%+v, timeout=%v", profile, timeout)
	}
	t.Setenv("EMBEDDING_TIMEOUT", "2m")
	if _, _, _, err := LoadEmbedding(); err == nil {
		t.Fatal("expected excessive timeout to be rejected")
	}
}
