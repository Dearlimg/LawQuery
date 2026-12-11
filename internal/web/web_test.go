package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestPageEntryPoints(t *testing.T) {
	router := gin.New()
	Register(router)
	for _, page := range []struct {
		path, marker string
	}{
		{"/", `href="/workspace"`},
		{"/workspace", `id="composer"`},
	} {
		t.Run(page.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, page.path, nil))
			if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), page.marker) {
				t.Fatalf("GET %s got HTTP %d, want a page containing %s", page.path, recorder.Code, page.marker)
			}
			if recorder.Header().Get("Cache-Control") != "no-cache" {
				t.Fatal("HTML entry point must be revalidated")
			}
		})
	}
}
