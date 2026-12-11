package controller

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
)

// eventFixture 同时实现 Consultant 与 eventConsultant，用来走新的事件流路径。
type eventFixture func(context.Context, consultation.Input, []consultation.Turn, *consultation.Emitter) (consultation.Result, status.Code)

func (f eventFixture) Run(context.Context, consultation.Input, []consultation.Turn) (consultation.Result, status.Code) {
	return consultation.Result{}, status.InternalError
}

func (f eventFixture) RunWithEvents(ctx context.Context, input consultation.Input, turns []consultation.Turn, emit *consultation.Emitter) (consultation.Result, status.Code) {
	return f(ctx, input, turns, emit)
}

type probeFrame struct {
	ID    string
	Event string
	Data  []string
}

func readFrames(t *testing.T, body []byte) []probeFrame {
	t.Helper()
	scanner := bufio.NewScanner(bytes.NewReader(body))
	var frames []probeFrame
	var current probeFrame
	flush := func() {
		if current.ID != "" || current.Event != "" || len(current.Data) > 0 {
			frames = append(frames, current)
		}
		current = probeFrame{}
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "id:"):
			current.ID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		case strings.HasPrefix(line, "event:"):
			current.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			current.Data = append(current.Data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
		// retry: 与 : ping 注释行不影响帧内容
	}
	if scanner.Err() != nil {
		t.Fatal(scanner.Err())
	}
	flush()
	return frames
}

func partTypes(frames []probeFrame) []string {
	var out []string
	for _, frame := range frames {
		if frame.ID == "" || len(frame.Data) == 0 {
			continue
		}
		var part struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(frame.Data[0]), &part) == nil && part.Type != "" {
			out = append(out, part.Type)
		}
	}
	return out
}

func eventStreamService(runs *atomic.Int32) eventFixture {
	return func(_ context.Context, _ consultation.Input, _ []consultation.Turn, emit *consultation.Emitter) (consultation.Result, status.Code) {
		runs.Add(1)
		emit.Start(consultation.StreamModeLive, false)
		emit.Status("searching", "正在检索审核资料", consultation.StateRunning)
		emit.StartStep("step-1", "正在推理与核对依据")
		emit.ToolInputStart("call_1", "search_statutes")
		emit.ToolInputDelta("call_1", `{"query":"测试"}`)
		emit.ToolInputAvailable("call_1", "search_statutes", nil)
		emit.ToolOutputAvailable("call_1", "search_statutes", status.OK, 12*time.Millisecond)
		emit.RetrievalStart("q-1", "测试")
		emit.SourceDocument(consultation.Hit{ID: "s1", Title: "测试法", Article: "第一条", DocumentType: "law"})
		emit.RetrievalSummary("q-1", []consultation.Hit{{ID: "s1"}}, 5*time.Millisecond)
		emit.TextStart(0)
		for _, r := range "流式答复" {
			emit.TextDelta(0, string(r))
		}
		emit.TextEnd(0)
		emit.FinishStep("step-1", 20*time.Millisecond, 100)
		emit.IssueMeta(0, status.Answered, []string{"s1"}, nil)
		emit.Citation([]corpus.Citation{{ID: "s1", Title: "测试法"}}, "2026-12-09")
		emit.Finish(status.OK, status.Completed, 100, false)
		return consultation.Result{
			RunID: "event-run", Status: status.Answered,
			Issues:    []consultation.Issue{{Status: status.Answered, Text: "流式答复", CitationIDs: []string{"s1"}}},
			Citations: []corpus.Citation{{ID: "s1", Title: "测试法"}},
		}, status.OK
	}
}

func startEventSession(t *testing.T, server *httptest.Server, client *http.Client) *http.Cookie {
	t.Helper()
	session, err := client.Get(server.URL + conversationPath)
	if err != nil {
		t.Fatal(err)
	}
	session.Body.Close()
	return session.Cookies()[0]
}

func postEvent(t *testing.T, server *httptest.Server, client *http.Client, cookie *http.Cookie, lastID string) []byte {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, server.URL+consultationPath, strings.NewReader(`{"message":"流式咨询"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set(idempotencyKey, "event-key")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	req.AddCookie(cookie)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected stream response: %d %v", res.StatusCode, res.Header)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestConsultationTypedPartStreamContract(t *testing.T) {
	var runs atomic.Int32
	server := httptest.NewServer(New(Dependencies{}, WithConsultations(eventStreamService(&runs))))
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second
	cookie := startEventSession(t, server, client)

	body := postEvent(t, server, client, cookie, "")
	text := string(body)
	firstLine := strings.Split(text, "\n")[0]
	if strings.TrimSpace(strings.TrimPrefix(firstLine, "event:")) != "progress" {
		t.Fatalf("legacy progress frame must stay first for old clients: %q", firstLine)
	}
	if !strings.Contains(text, "retry: 3000") {
		t.Fatal("missing SSE retry field")
	}
	if !strings.Contains(text, "data: [DONE]") {
		t.Fatal("missing [DONE] sentinel")
	}

	frames := readFrames(t, body)
	types := partTypes(frames)
	want := []string{
		consultation.PartStart, consultation.PartStatus, consultation.PartStartStep,
		consultation.PartToolInputStart, consultation.PartToolInputDelta, consultation.PartToolInputAvailable,
		consultation.PartToolOutputAvailable, consultation.PartRetrievalStart,
		consultation.PartSourceDocument, consultation.PartRetrievalSummary,
		consultation.PartTextStart,
		consultation.PartTextDelta, consultation.PartTextDelta, consultation.PartTextDelta, consultation.PartTextDelta,
		consultation.PartTextEnd, consultation.PartFinishStep, consultation.PartIssueMeta,
		consultation.PartCitation, consultation.PartFinish,
	}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected part sequence:\n got %v\nwant %v", types, want)
	}

	// id 必须严格单调递增，供 Last-Event-ID 续流。
	var previous int64
	for _, frame := range frames {
		if frame.ID == "" {
			continue
		}
		id, err := strconv.ParseInt(frame.ID, 10, 64)
		if err != nil {
			t.Fatalf("invalid id %q", frame.ID)
		}
		if id != previous+1 {
			t.Fatalf("non-monotonic id: %d after %d", id, previous)
		}
		previous = id
	}

	// 旧 issue / result 帧仍在，保证 api() 的 envelope 契约。
	var sawIssue, sawResult bool
	for _, frame := range frames {
		if frame.Event == "issue" {
			sawIssue = true
		}
		if frame.Event == "result" {
			sawResult = true
		}
	}
	if !sawIssue || !sawResult {
		t.Fatalf("legacy frames lost: issue=%t result=%t", sawIssue, sawResult)
	}
	if runs.Load() != 1 {
		t.Fatalf("consultation ran %d times", runs.Load())
	}
}

func TestConsultationResumeFromLastEventID(t *testing.T) {
	var runs atomic.Int32
	server := httptest.NewServer(New(Dependencies{}, WithConsultations(eventStreamService(&runs))))
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second
	cookie := startEventSession(t, server, client)

	postEvent(t, server, client, cookie, "")
	body := postEvent(t, server, client, cookie, "3")
	frames := readFrames(t, body)

	var sawPart, sawResult, sawDone bool
	for _, frame := range frames {
		if frame.ID != "" {
			sawPart = true
			id, err := strconv.ParseInt(frame.ID, 10, 64)
			if err != nil || id <= 3 {
				t.Fatalf("resume replayed a non-incremental frame: id=%s", frame.ID)
			}
		}
		if frame.Event == "result" {
			sawResult = true
		}
		if len(frame.Data) > 0 && frame.Data[0] == "[DONE]" {
			sawDone = true
		}
	}
	if !sawPart || !sawResult || !sawDone {
		t.Fatalf("incomplete resume: part=%t result=%t done=%t", sawPart, sawResult, sawDone)
	}
	if runs.Load() != 1 {
		t.Fatalf("resume re-ran the consultation: %d runs", runs.Load())
	}
}
