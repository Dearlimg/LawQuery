package embedding

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEmbedSendsDocumentAndQueryTypes(t *testing.T) {
	for _, tc := range []struct {
		kind Kind
		wire string
	}{
		{kind: Document, wire: "document"},
		{kind: Query, wire: "query"},
	} {
		t.Run(tc.wire, func(t *testing.T) {
			const input = " 劳动合同条款 "
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Model string `json:"model"`
					Input struct {
						Texts []string `json:"texts"`
					} `json:"input"`
					Parameters struct {
						Dimension  int    `json:"dimension"`
						TextType   string `json:"text_type"`
						OutputType string `json:"output_type"`
					} `json:"parameters"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
					r.Header.Get("Authorization") != "Bearer fixture-key" {
					t.Errorf("unexpected method or request headers: %s %v", r.Method, r.Header)
				}
				if request.Model != "text-embedding-v4" || len(request.Input.Texts) != 1 || request.Input.Texts[0] != input {
					t.Errorf("unexpected model or input: %+v", request)
				}
				if request.Parameters.Dimension != 1024 || request.Parameters.OutputType != "dense" ||
					request.Parameters.TextType != tc.wire {
					t.Errorf("unexpected parameters: %+v", request.Parameters)
				}
				fmt.Fprint(w, responseWithVector("0.75"+strings.Repeat(",0", 1023)))
			}))
			defer server.Close()
			client := fixtureClient(server)
			vector, err := client.Embed(t.Context(), input, tc.kind)
			if err != nil || len(vector) != 1024 || vector[0] != 0.75 {
				t.Fatalf("embed response length=%d, err=%v", len(vector), err)
			}
		})
	}
}

func TestEmbedRejectsInvalidProviderResponses(t *testing.T) {
	valid := responseWithVector("0.75" + strings.Repeat(",0", 1023))
	for _, tc := range []struct {
		name   string
		body   string
		status int
	}{
		{name: "HTTP error", body: `{"message":"fixture-key"}`, status: http.StatusUnauthorized},
		{name: "wrong dimension", body: responseWithVector("0.75"), status: http.StatusOK},
		{name: "all zero", body: responseWithVector("0" + strings.Repeat(",0", 1023)), status: http.StatusOK},
		{name: "overflow", body: responseWithVector("1e99" + strings.Repeat(",0", 1023)), status: http.StatusOK},
		{name: "null coordinate", body: responseWithVector("0.75,null" + strings.Repeat(",0", 1022)), status: http.StatusOK},
		{name: "oversized", body: valid + strings.Repeat(" ", 1<<20), status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			vector, err := fixtureClient(server).Embed(t.Context(), "test input", Document)
			if err == nil || vector != nil || strings.Contains(err.Error(), "fixture-key") {
				t.Fatalf("expected safe response error, got length=%d, err=%v", len(vector), err)
			}
		})
	}
}

func TestProfileDigestUsesSnapshotFields(t *testing.T) {
	profile := Profile{Endpoint: "https://example.com/embed", Model: "text-embedding-v4", Dimensions: 1024}
	const snapshotJSON = `{"endpoint":"https://example.com/embed","model":"text-embedding-v4","dimensions":1024}`
	if got, want := profile.Digest(), sha256.Sum256([]byte(snapshotJSON)); got != want {
		t.Errorf("profile digest = %x, want %x", got, want)
	}
}

func TestEmbedDoesNotFollowRedirects(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/receive" {
			t.Error("redirect was followed")
			return
		}
		http.Redirect(w, r, "/receive", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	if _, err := fixtureClient(server).Embed(t.Context(), "test input", Query); err == nil {
		t.Fatal("expected redirect response error")
	}
}

func TestEmbedPreservesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	profile := Profile{Endpoint: "https://example.invalid/embed", Model: "text-embedding-v4", Dimensions: 1024}
	client := New(profile, "fixture-key", time.Second)
	if _, err := client.Embed(ctx, "test input", Query); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
}

func fixtureClient(server *httptest.Server) *Client {
	profile := Profile{Endpoint: server.URL, Model: "text-embedding-v4", Dimensions: 1024}
	client := New(profile, "fixture-key", time.Second)
	client.http.Transport = server.Client().Transport
	return client
}

func responseWithVector(values string) string {
	return `{"request_id":"fixture","output":{"embeddings":[{"text_index":0,"embedding":[` + values +
		`]}]},"usage":{"total_tokens":4}}`
}
