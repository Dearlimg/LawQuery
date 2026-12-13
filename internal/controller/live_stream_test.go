//go:build live

// 真机端到端联调入口：默认不参与 go test ./...，需显式 -tags live + DEEPSEEK_API_KEY。
// 覆盖完整生产链路 controller → Service.RunWithEvents → Runner.RunStream →
// deepseek.Client.Stream → controller SSE 帧，验证 typed part 是真实逐字流。
package controller

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/logic/consultation"
	"LawQuery/pkg/deepseek"
)

type liveCorpus struct{}

func (liveCorpus) Active(context.Context) (corpus.Snapshot, error) {
	return corpus.Snapshot{ID: "live-snapshot", VerifiedOn: "2026-12-09"}, nil
}

func (liveCorpus) Find(_ context.Context, _ corpus.Snapshot, _ corpus.Query) ([]corpus.Citation, error) {
	return []corpus.Citation{{
		ID: "live-1", Title: "中华人民共和国劳动合同法", Article: "第八十二条",
		DocumentType: corpus.DocumentStatute,
		Excerpt:      "用人单位自用工之日起超过一个月不满一年未与劳动者订立书面劳动合同的，应当向劳动者每月支付二倍的工资。",
	}}, nil
}

func TestLiveConsultationTypedPartStream(t *testing.T) {
	key := strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
	if key == "" {
		t.Skip("DEEPSEEK_API_KEY not set; run with -tags live after exporting the key")
	}
	client := deepseek.New("https://api.deepseek.com/chat/completions", key, "deepseek-flash", 30*time.Second)
	service := consultation.New(client, liveCorpus{}, agent.DefaultLimits(), nil).WithApplicabilityReview()
	server := httptest.NewServer(New(Dependencies{}, WithConsultations(service)))
	defer server.Close()
	httpClient := server.Client()
	httpClient.Timeout = 90 * time.Second

	session, err := httpClient.Get(server.URL + conversationPath)
	if err != nil {
		t.Fatal(err)
	}
	session.Body.Close()
	cookie := session.Cookies()[0]

	req, err := http.NewRequest(http.MethodPost, server.URL+consultationPath,
		strings.NewReader(`{"message":"公司一直没跟我签书面劳动合同，我可以主张二倍工资吗？"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set(idempotencyKey, "live-stream-key")
	req.AddCookie(cookie)
	started := time.Now()
	res, err := httpClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}

	counts := make(map[string]int)
	var text string
	var firstTextSeq int64
	var sawDone, sawResult bool
	for _, frame := range readLiveFrames(string(body)) {
		if frame.data == "[DONE]" {
			sawDone = true
			continue
		}
		if frame.event == "result" {
			sawResult = true
			var envelope struct {
				Code string `json:"code"`
			}
			if json.Unmarshal([]byte(frame.data), &envelope) == nil && envelope.Code != "ok" {
				t.Fatalf("unexpected result code %s", envelope.Code)
			}
			continue
		}
		if frame.id == "" {
			continue
		}
		var part struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
		}
		if json.Unmarshal([]byte(frame.data), &part) != nil || part.Type == "" {
			continue
		}
		counts[part.Type]++
		if part.Type == "text-reset" {
			text = ""
		}
		if part.Type == "text-delta" {
			text += part.Delta
			if firstTextSeq == 0 {
				firstTextSeq = parseLiveID(frame.id)
			}
		}
	}

	t.Logf("elapsed=%s parts=%d text-delta=%d text=%q", time.Since(started).Round(time.Millisecond),
		len(counts), counts["text-delta"], text)
	for _, want := range []string{"start", "start-step", "finish-step", "tool-input-start",
		"tool-output-available", "text-start", "text-delta", "text-end", "finish"} {
		if counts[want] == 0 {
			t.Errorf("missing part type %s (counts=%v)", want, counts)
		}
	}
	if counts["tool-input-delta"] != 0 || counts["reasoning-delta"] != 0 {
		t.Fatal("raw model data entered the consultation stream")
	}
	if counts["text-delta"] < 10 {
		t.Errorf("answer did not arrive incrementally: only %d text-delta", counts["text-delta"])
	}
	if !sawDone || !sawResult {
		t.Errorf("missing terminal frames: done=%t result=%t", sawDone, sawResult)
	}
	if firstTextSeq == 0 {
		t.Error("no text-delta sequence observed")
	}
}

type liveFrame struct {
	id    string
	event string
	data  string
}

func readLiveFrames(body string) []liveFrame {
	var frames []liveFrame
	var current liveFrame
	flush := func() {
		if current.id != "" || current.event != "" || current.data != "" {
			frames = append(frames, current)
		}
		current = liveFrame{}
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "id:"):
			current.id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		case strings.HasPrefix(line, "event:"):
			current.event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			current.data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
	flush()
	return frames
}

func parseLiveID(value string) int64 {
	var id int64
	for _, r := range value {
		if r < '0' || r > '9' {
			return id
		}
		id = id*10 + int64(r-'0')
	}
	return id
}
