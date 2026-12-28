package rerank

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestDashScope(t *testing.T) {
	const ok = `{"output":{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.2}]}}`
	for name, body := range map[string]string{
		"ok":        ok,
		"tie":       `{"output":{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.9}]}}`,
		"duplicate": `{"output":{"results":[{"index":0,"relevance_score":1},{"index":0,"relevance_score":0}]}}`,
		"missing":   `{"output":{"results":[{"relevance_score":1},{"index":1,"relevance_score":0}]}}`,
		"outside":   `{"output":{"results":[{"index":2,"relevance_score":1},{"index":0,"relevance_score":0}]}}`,
		"partial":   `{"output":{"results":[{"index":1,"relevance_score":1}]}}`,
		"garbage":   ok + "xxx", "quota": "", "slow": "",
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Model string
					Input struct {
						Query     string
						Documents []string
					}
					Parameters struct {
						N int `json:"top_n"`
					}
				}
				if json.NewDecoder(r.Body).Decode(&request) != nil || request.Model != "model" || request.Input.Query != "问" ||
					!slices.Equal(request.Input.Documents, []string{"甲", "乙"}) || request.Parameters.N != 2 ||
					r.Header.Get("Authorization") != "Bearer key" || r.Method != "POST" {
					t.Error("wrong request")
				}
				switch name {
				case "quota":
					w.WriteHeader(429)
				case "slow":
					time.Sleep(100 * time.Millisecond)
				default:
					fmt.Fprint(w, body)
				}
			}))
			defer srv.Close()
			c := New("key", "model", time.Second)
			if name == "slow" {
				c.http.Timeout = 25 * time.Millisecond
			}
			c.url = srv.URL
			order, err := c.Rank(t.Context(), "问", []string{"甲", "乙"})
			if name == "tie" {
				if err != nil || !slices.Equal(order, []int{0, 1}) {
					t.Fatal(order, err)
				}
			} else if name == "ok" {
				if err != nil || !slices.Equal(order, []int{1, 0}) {
					t.Fatal(order, err)
				}
			} else if err == nil {
				t.Fatal("accepted invalid response")
			}
		})
	}
}
