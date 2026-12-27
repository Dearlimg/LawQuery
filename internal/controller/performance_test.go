package controller

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
	"github.com/gin-gonic/gin"
)

func BenchmarkStreamLog(b *testing.B) {
	for b.Loop() {
		l := newStreamLog()
		for i := int64(1); i <= 600; i++ {
			l.Wait()
			l.Append(i, consultation.Part{})
			frames, _ := l.After(i - 1)
			if len(frames) != 1 {
				b.Fatal(len(frames))
			}
		}
	}
}

type perfStream struct{ consultFixture }

func (perfStream) RunWithEvents(_ context.Context, _ consultation.Input, _ []consultation.Turn, e *consultation.Emitter) (consultation.Result, status.Code) {
	for range 128 {
		e.TextDelta(0, "abc")
	}
	return consultation.Result{Status: status.Answered}, status.OK
}

// Fresh anonymous session per sample. Percentiles cover ServeHTTP only.
func BenchmarkConsultationHTTP(b *testing.B) {
	var samples []time.Duration
	for b.Loop() {
		router := New(Dependencies{}, WithConsultations(perfStream{}))
		session := httptest.NewRecorder()
		router.ServeHTTP(session, httptest.NewRequest("GET", conversationPath, nil))
		req := httptest.NewRequest("POST", consultationPath, strings.NewReader(`{"message":"test"}`))
		req.AddCookie(session.Result().Cookies()[0])
		req.Header.Set(idempotencyKey, "stream-key")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		w := httptest.NewRecorder()
		start := benchmarkNow()
		router.ServeHTTP(w, req)
		samples = append(samples, benchmarkNow()-start)
		if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte("event:result")) || bytes.Count(w.Body.Bytes(), []byte("id: ")) != 128 {
			b.Fatal(w.Body.String())
		}
	}
	slices.Sort(samples)
	for _, p := range []int{50, 95, 99} {
		b.ReportMetric(float64(samples[(len(samples)*p-1)/100])/1000, map[int]string{50: "p50-us", 95: "p95-us", 99: "p99-us"}[p])
	}
}

func TestStreamLogWrap(t *testing.T) {
	l := newStreamLog()
	for i := 1; i <= maxStreamFrames+7; i++ {
		l.Append(int64(i), consultation.Part{})
	}
	frames, _ := l.After(0)
	if len(frames) != maxStreamFrames {
		t.Fatal(len(frames))
	}
	for i, f := range frames {
		if f.Seq != int64(i+8) {
			t.Fatal(i, f.Seq)
		}
	}
	tail, _ := l.After(maxStreamFrames - 1)
	if len(tail) != 8 || tail[0].Seq != maxStreamFrames {
		t.Fatal(len(tail))
	}
}

func TestStreamDisconnectReleasesReaders(t *testing.T) {
	l := newStreamLog()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	serve := func(ctx context.Context, done chan streamOutcome) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequestWithContext(ctx, "GET", "/", nil)
		serveConsultationStream(c, l, 1, done, nil)
	}
	const readers = 32
	exited := make(chan struct{}, readers)
	for range readers {
		go func() { serve(t.Context(), nil); exited <- struct{}{} }()
	}
	wake := l.Wait()
	cancel()
	serve(ctx, make(chan streamOutcome, 1))
	select {
	case <-wake:
	default:
		t.Fatal("missing terminal signal")
	}
	deadline := time.After(2 * time.Second)
	for range readers {
		select {
		case <-exited:
		case <-deadline:
			t.Fatal("reader stuck")
		}
	}
	if out := l.Outcome(); out == nil || out.result.Status != status.Cancelled {
		t.Fatal(out)
	}
}

func TestWatchRunCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		watchRun(ctx, func(ctx context.Context) (bool, error) {
			select {
			case <-started:
			default:
				close(started)
			}
			<-ctx.Done()
			return false, ctx.Err()
		}, cancel)
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("poll not started")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("poll leaked")
	}
}

func TestRequestTiming(t *testing.T) {
	var logs bytes.Buffer
	r := New(Dependencies{}, WithRequestLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", conversationPath+"?secret=private", nil))
	line := logs.String()
	if !strings.Contains(line, conversationPath) || !strings.Contains(line, "elapsed_us") || strings.Contains(line, "secret") {
		t.Fatal(line)
	}
}
