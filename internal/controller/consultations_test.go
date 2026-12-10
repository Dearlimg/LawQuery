package controller

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
)

func TestConsultationStreamsBeforeCompletionAndReplays(t *testing.T) {
	release := make(chan struct{})
	var runs atomic.Int32
	service := consultFixture(func(ctx context.Context, _ consultation.Input, _ []consultation.Turn) (consultation.Result, status.Code) {
		runs.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return consultation.Result{
			RunID: "stream-run", Status: status.NeedsClarification,
			Issues: []consultation.Issue{{Status: status.NeedsClarification, Text: "请补充时间。"}},
		}, status.OK
	})
	server := httptest.NewServer(New(Dependencies{}, WithConsultations(service)))
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second
	session, err := client.Get(server.URL + conversationPath)
	if err != nil {
		t.Fatal(err)
	}
	session.Body.Close()
	cookie := session.Cookies()[0]
	submit := func(body string, withCookie bool) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, server.URL+consultationPath, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set(idempotencyKey, "stream-key")
		if withCookie {
			req.AddCookie(cookie)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return res
	}
	const input = `{"message":"流式咨询"}`
	res := submit(input, true)
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected stream response: %d %v", res.StatusCode, res.Header)
	}
	scan := bufio.NewScanner(res.Body)
	if !scan.Scan() || strings.TrimSpace(strings.TrimPrefix(scan.Text(), "event:")) != "progress" {
		t.Fatalf("progress was not flushed before the consultant finished: %q %v", scan.Text(), scan.Err())
	}
	close(release)

	checkResult := func(scan *bufio.Scanner) {
		t.Helper()
		var gotIssue, gotResult bool
		var event string
		for scan.Scan() {
			line := scan.Text()
			switch {
			case strings.HasPrefix(line, "event:"):
				event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				switch event {
				case "issue":
					var issue consultation.Issue
					gotIssue = json.Unmarshal([]byte(data), &issue) == nil && issue.Text == "请补充时间。"
				case "result":
					var result struct {
						Code status.Code         `json:"code"`
						Data consultation.Result `json:"data"`
					}
					gotResult = gotIssue && json.Unmarshal([]byte(data), &result) == nil &&
						result.Code == status.OK && result.Data.RunID == "stream-run"
				}
			}
		}
		if scan.Err() != nil || !gotResult {
			t.Fatalf("incomplete event sequence: issue=%t result=%t error=%v", gotIssue, gotResult, scan.Err())
		}
	}
	checkResult(scan)
	checkResult(bufio.NewScanner(submit(input, true).Body))
	if runs.Load() != 1 {
		t.Fatalf("replay ran consultation again: %d runs", runs.Load())
	}
	missing := submit(input, false)
	if missing.StatusCode != http.StatusNotFound || !strings.HasPrefix(missing.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("validation should return HTTP JSON: %d %v", missing.StatusCode, missing.Header)
	}
}

type consultFixture func(context.Context, consultation.Input, []consultation.Turn) (consultation.Result, status.Code)

func (f consultFixture) Run(ctx context.Context, input consultation.Input, turns []consultation.Turn) (consultation.Result, status.Code) {
	return f(ctx, input, turns)
}

func TestConsultationReplayAndCancellation(t *testing.T) {
	started := make(chan struct{})
	service := consultFixture(func(ctx context.Context, _ consultation.Input, _ []consultation.Turn) (consultation.Result, status.Code) {
		close(started)
		<-ctx.Done()
		return consultation.Result{RunID: "fixture-run", Status: status.Answered}, status.OK
	})
	router := New(Dependencies{}, WithConsultations(service))
	call := func(method, path, key, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", key)
		if cookie != nil {
			request.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}

	session := call(http.MethodGet, conversationPath, "", "", nil)
	cookies := session.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly {
		t.Fatal("missing HttpOnly session")
	}
	cookie := cookies[0]
	const key = "request-key"
	const body = `{"message":"第一次咨询"}`
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() { finished <- call(http.MethodPost, consultationPath, key, body, cookie) }()
	<-started

	mismatch := call(http.MethodPost, consultationPath, key, `{"message":"其他内容"}`, cookie)
	ownerMismatch := call(http.MethodPost, cancelPath, key, "", nil)
	cancellation := call(http.MethodPost, cancelPath, key, "", cookie)
	original := <-finished
	replay := call(http.MethodPost, consultationPath, key, body, cookie)
	for _, test := range []struct {
		response *httptest.ResponseRecorder
		httpCode int
		code     status.Code
		outcome  status.Code
	}{
		{mismatch, http.StatusConflict, status.IdempotencyConflict, ""},
		{ownerMismatch, http.StatusNotFound, status.NotFound, ""},
		{cancellation, http.StatusAccepted, status.CancelRequested, ""},
		{original, http.StatusOK, status.OK, status.Cancelled},
		{replay, http.StatusOK, status.OK, status.Cancelled},
	} {
		var envelope struct {
			Code      status.Code         `json:"code"`
			RequestID string              `json:"request_id"`
			Data      consultation.Result `json:"data"`
		}
		err := json.Unmarshal(test.response.Body.Bytes(), &envelope)
		if err != nil || test.response.Code != test.httpCode || envelope.Code != test.code ||
			envelope.RequestID == "" || envelope.Data.Status != test.outcome {
			t.Fatalf("unexpected response: %d %s", test.response.Code, test.response.Body.String())
		}
	}
}

func TestAPIStatusEnvelope(t *testing.T) {
	router := New(Dependencies{})
	for _, test := range []struct {
		name, method, path, media, body string
		httpCode                        int
		code                            status.Code
	}{
		{"unknown route", http.MethodGet, consultationPath + "/", "", "", http.StatusNotFound, status.NotFound},
		{"unsupported method", http.MethodPut, consultationPath, "", "", http.StatusMethodNotAllowed, status.MethodNotAllowed},
		{"unsupported media", http.MethodPost, consultationPath, "text/plain", "", http.StatusUnsupportedMediaType, status.UnsupportedMedia},
		{"payload too large", http.MethodPost, consultationPath, "application/json",
			strings.Repeat(" ", requestBodyBytes+1), http.StatusRequestEntityTooLarge, status.PayloadTooLarge},
		{"unexpected request field", http.MethodPost, consultationPath, "application/json",
			`{"message":"测试","extra":true}`, http.StatusBadRequest, status.BadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
			req.Header.Set("Content-Type", test.media)
			req.Header.Set(idempotencyKey, "fixture-key")
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)

			var payload envelope
			if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if res.Code != test.httpCode || payload.Code != test.code || payload.Message == "" ||
				payload.Data != nil || payload.RequestID == "" || payload.RequestID != res.Header().Get(requestIDHeader) {
				t.Fatalf("unexpected status envelope: %d %s", res.Code, res.Body.String())
			}
		})
	}
}

func TestConsultationRejectsCrossOrigin(t *testing.T) {
	router := New(Dependencies{}, WithConsultations(nil))
	req := httptest.NewRequest(http.MethodPost, consultationPath, strings.NewReader(`{"message":"测试"}`))
	req.Header.Set("Origin", "https://outside.example")
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("unexpected status %d", res.Code)
	}
}
