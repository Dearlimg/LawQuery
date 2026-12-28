//go:build live

package consultation

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"

	"LawQuery/internal/status"
)

// Explicitly opt in to ten billable consultations. Keep the full sample even
// if one run fails. A partial answer can still have status answered.
func TestWageRepeatLive(t *testing.T) {
	if os.Getenv("LAWQUERY_REPEAT") != "1" {
		t.Skip("set LAWQUERY_REPEAT=1 to run ten live consultations")
	}
	const runs, concurrency = 10, 3
	svc := liveService(t)
	var wg sync.WaitGroup
	sem := make(chan struct{}, concurrency)
	for i := range runs {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			var buf bytes.Buffer
			s := *svc
			s.logger = slog.New(slog.NewJSONHandler(&buf, nil))
			var queries []string
			var tokens int
			stream := NewEmitter("probe", func(_ int64, p Part) {
				switch p.Type {
				case PartRetrievalStart:
					queries = append(queries, p.Query)
				case PartFinish:
					tokens = p.Tokens
				}
			})
			r, code := s.RunWithEvents(t.Context(), Input{Message: "公司拖欠工资，我可以怎么处理？"}, nil, stream)
			raw, _ := json.Marshal(r)
			t.Logf("RESULT %d %v %s", i, code, raw)
			var body strings.Builder
			for _, issue := range r.Issues {
				body.WriteString(issue.Text)
			}
			var articles []string
			for _, c := range r.Citations {
				if c.Title == mediationLaw {
					articles = append(articles, c.Article)
				}
			}
			release := ""
			if r.SnapshotID != nil {
				release = *r.SnapshotID
			}
			t.Logf("sample=%d release=%s code=%s status=%s stop=%s tokens=%d queries=%q articles=%v answer=%s\n%s",
				i, release, code, r.Status, r.StopReason, tokens, queries, articles, body.String(), buf.String())
			if code != status.OK || release == "" || r.Status != status.Answered || r.StopReason != status.Completed {
				t.Errorf("sample %d did not complete normally", i)
			}
		})
	}
	wg.Wait()
}
