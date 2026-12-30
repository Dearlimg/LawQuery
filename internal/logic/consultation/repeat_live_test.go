//go:build live

package consultation

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"LawQuery/internal/status"
)

// Explicitly opt in to ten billable consultations. Keep the full sample even
// if one run fails. A partial answer can still have status answered.
func TestWageRepeatLive(t *testing.T) {
	if os.Getenv("LAWQUERY_REPEAT") != "1" {
		t.Skip("set LAWQUERY_REPEAT=1 to run ten live consultations")
	}
	repeatLive(t, []string{"公司拖欠工资，我可以怎么处理？"}, 3)
}

// Four interleaved scenarios, ten independent consultations each.
func TestCrossDomainRepeatLive(t *testing.T) {
	if os.Getenv("LAWQUERY_CROSS_REPEAT") != "1" {
		t.Skip("opt in to 40 billable consultations")
	}
	repeatLive(t, []string{
		"签了买卖合同，我已经付了款，对方过了约定日期还不交货，我该怎么办？",
		"租房合同到期，我已经退房交了钥匙，房东一直不退押金，我该怎么办？",
		"我骑自行车被汽车撞伤，已经报警并就医，接下来怎么索赔？",
		"我在商场买的电饭煲用了两天就坏了，商家拒绝退换，我该怎么办？",
	}, 4)
}

func repeatLive(t *testing.T, questions []string, concurrency int) {
	const runs = 10
	var filter []string
	if raw := os.Getenv("LAWQUERY_CROSS_FILTER"); len(questions) > 1 && raw != "" {
		filter = strings.Split(raw, ",")
		for _, value := range filter {
			index, err := strconv.Atoi(value)
			if err != nil || index < 0 || index >= len(questions) || strconv.Itoa(index) != value {
				t.Fatal("invalid LAWQUERY_CROSS_FILTER: use zero-based indices separated by commas")
			}
		}
	}
	svc := liveService(t)
	var wg sync.WaitGroup
	var denied atomic.Bool
	sem := make(chan struct{}, concurrency)
	for i := range runs * len(questions) {
		if len(filter) > 0 && !slices.Contains(filter, strconv.Itoa(i%len(questions))) {
			continue
		}
		sem <- struct{}{}
		if denied.Load() {
			<-sem
			t.Errorf("provider denied access, stopped after scheduling %d samples", i)
			break
		}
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
			r, code := s.RunWithEvents(t.Context(), Input{Message: questions[i%len(questions)]}, nil, stream)
			if accessDenied(buf.Bytes()) {
				denied.Store(true)
			}
			raw, _ := json.Marshal(r)
			t.Logf("RESULT %d %v %s", i, code, raw)
			var body strings.Builder
			for _, issue := range r.Issues {
				body.WriteString(issue.Text)
			}
			var articles []string
			for _, c := range r.Citations {
				if len(questions) > 1 {
					articles = append(articles, c.Title+c.Article)
				} else if c.Title == mediationLaw {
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

func accessDenied(log []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(log))
	for {
		var event struct {
			Status int `json:"provider_status"`
		}
		if dec.Decode(&event) != nil {
			return false
		}
		switch event.Status {
		case 401, 402, 403:
			return true
		}
	}
}

func TestRepeatStopsOnAccessDenial(t *testing.T) {
	if !accessDenied([]byte(`{"stage":"start"}{"provider_status":403}`)) || accessDenied([]byte(`{"provider_status":503}`)) {
		t.Fatal("unexpected provider classification")
	}
}
