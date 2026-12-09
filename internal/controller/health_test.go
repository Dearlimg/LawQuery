package controller

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealth(t *testing.T) {
	ok := func(context.Context) error { return nil }
	down := func(context.Context) error { return errors.New("private connection details") }

	for _, test := range []struct {
		name         string
		path         string
		dependencies Dependencies
		status       int
		body         string
	}{
		{"live", "/health/live", Dependencies{down, down, down}, 200, "ok"},
		{"ready", "/health/ready", Dependencies{ok, ok, ok}, 200, "ok"},
		{"degraded", "/health/ready", Dependencies{ok, ok, down}, 200, "degraded"},
		{"unready", "/health/ready", Dependencies{ok, down, ok}, 503, "unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			New(test.dependencies).ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
			if response.Code != test.status || !strings.Contains(response.Body.String(), test.body) ||
				strings.Contains(response.Body.String(), "private connection details") {
				t.Fatalf("unexpected response %d %s", response.Code, response.Body.String())
			}
		})
	}
}
