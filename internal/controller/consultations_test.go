package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
)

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
