package deepseek

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"LawQuery/internal/logic/agent"
)

// collect 把若干片段按给定切分方式喂入解析器，返回拼接后的正文与闭合事件数。
func collect(t *testing.T, full string, cut func(string) []string) (map[int]string, int) {
	t.Helper()
	extractor := NewArgumentTextExtractor()
	texts := make(map[int]string)
	done := 0
	apply := func(deltas []TextDelta) {
		for _, delta := range deltas {
			if delta.Done {
				done++
				continue
			}
			texts[delta.IssueIndex] += delta.Text
		}
	}
	for _, part := range cut(full) {
		apply(extractor.Push(part))
	}
	apply(extractor.Close())
	return texts, done
}

func cutBy(n int) func(string) []string {
	return func(s string) []string {
		runes := []rune(s)
		var out []string
		for i := 0; i < len(runes); i += n {
			end := min(i+n, len(runes))
			out = append(out, string(runes[i:end]))
		}
		return out
	}
}

func whole(s string) []string { return []string{s} }

func TestArgumentTextExtractorMatchesFinalAnswer(t *testing.T) {
	// 真机实测形态：带空格的 pretty JSON、中文 UTF-8 明文、issues 数组。
	const answer = "发生劳动争议后，应在知道或应当知道权利被侵害之日起一年内申请劳动仲裁。"
	full := `{"issues": [{"status": "answered", "text": "` + answer + `", "citation_ids": ["source-1"]}]}`
	for _, tc := range []struct {
		name string
		cut  func(string) []string
	}{
		{"whole", whole},
		{"per-rune", cutBy(1)},
		{"per-3-runes", cutBy(3)},
		{"per-7-runes", cutBy(7)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			texts, done := collect(t, full, tc.cut)
			if texts[0] != answer {
				t.Fatalf("extracted %q, want %q", texts[0], answer)
			}
			if done != 1 {
				t.Fatalf("got %d text-end events, want 1", done)
			}
		})
	}
}

func TestArgumentTextExtractorUnicodeEscapeSplitAcrossFragments(t *testing.T) {
	// \u6839\u636e 在任意字节处被切断，包括 \u 与 hex 数字之间。
	const full = `{"issues":[{"text":"\u6839\u636e\u6cd5"}]}`
	for _, n := range []int{1, 2, 3, 5} {
		texts, _ := collect(t, full, cutBy(n))
		if texts[0] != "根据法" {
			t.Fatalf("cut %d: got %q, want 根据法", n, texts[0])
		}
	}
}

func TestArgumentTextExtractorSurrogatePairAndEscapes(t *testing.T) {
	// 代理对 emoji + 常见转义；JSON 里的引号不能提前结束字符串。
	const full = `{"issues":[{"text":"第一行\n第二行 \"引号\" 反斜杠 \\ 制表\t表情\uD83D\uDE00结束"}]}`
	want := "第一行\n第二行 \"引号\" 反斜杠 \\ 制表\t表情\U0001F600结束"
	for _, n := range []int{1, 2, 4} {
		texts, _ := collect(t, full, cutBy(n))
		if texts[0] != want {
			t.Fatalf("cut %d: got %q, want %q", n, texts[0], want)
		}
	}
}

func TestArgumentTextExtractorSplitsUTF8RuneAcrossFragments(t *testing.T) {
	// 按字节切分，把多字节 UTF-8 从中间劈开。
	const full = `{"issues":[{"text":"劳\u52a8仲裁"}]}`
	runes := []byte(full)
	var fragments []string
	for i := 0; i < len(runes); i += 2 {
		end := min(i+2, len(runes))
		fragments = append(fragments, string(runes[i:end]))
	}
	extractor := NewArgumentTextExtractor()
	var got string
	for _, part := range fragments {
		for _, delta := range extractor.Push(part) {
			if !delta.Done {
				got += delta.Text
			}
		}
	}
	for _, delta := range extractor.Close() {
		if !delta.Done {
			got += delta.Text
		}
	}
	if got != "劳动"+"仲裁" {
		t.Fatalf("got %q", got)
	}
}

func TestArgumentTextExtractorIgnoresNonTextFields(t *testing.T) {
	// status / citation_ids / 嵌套对象里的 text 都不能混进答案。
	const full = `{"meta":{"text":"不该出现"},"issues":[{"status":"answered","text":"正文A","citation_ids":["text","x"]},{"status":"needs_review","text":"正文B","citation_ids":[]}]}`
	texts, done := collect(t, full, cutBy(1))
	if texts[0] != "正文A" || texts[1] != "正文B" {
		t.Fatalf("unexpected texts: %#v", texts)
	}
	if done != 2 {
		t.Fatalf("got %d text-end events, want 2", done)
	}
}

func TestArgumentTextExtractorStringContainingTextKeyword(t *testing.T) {
	// 答案里出现字面 "text" 不能让解析器错乱。
	const full = `{"issues":[{"text":"字段名 \"text\" 与 \"issues\" 只是数据"}]}`
	texts, _ := collect(t, full, cutBy(2))
	if texts[0] != `字段名 "text" 与 "issues" 只是数据` {
		t.Fatalf("got %q", texts[0])
	}
}

// sseToolFrame 复刻真机 chunk：首片带 id/name，后续片只有 index+arguments。
func sseToolFrame(index int, id, name, args string) string {
	call := map[string]any{"index": index, "function": map[string]any{"arguments": args}}
	if id != "" {
		call["id"] = id
		call["type"] = "function"
		call["function"] = map[string]any{"name": name, "arguments": args}
	}
	frame := map[string]any{
		"choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"tool_calls": []any{call}}, "finish_reason": nil,
		}},
	}
	encoded, _ := json.Marshal(frame)
	return "data: " + string(encoded) + "\n\n"
}

func sseFinish(reason string) string {
	frame := map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": reason}},
	}
	encoded, _ := json.Marshal(frame)
	return "data: " + string(encoded) + "\n\n"
}

func sseUsage(total int) string {
	frame := map[string]any{"choices": []any{}, "usage": map[string]any{"total_tokens": total}}
	encoded, _ := json.Marshal(frame)
	return "data: " + string(encoded) + "\n\n"
}

func TestStreamReassemblesToolCallsIncrementally(t *testing.T) {
	const answer = "根据劳动合同法第八十二条，用人单位未签书面合同应支付二倍工资。"
	full := `{"issues":[{"status":"answered","text":"` + answer + `","citation_ids":["source-1"]}]}`
	var body strings.Builder
	body.WriteString(sseToolFrame(0, "call_1", "submit_answer", ""))
	// 逐字符发送，模拟真机 72 片形态
	for _, r := range full {
		body.WriteString(sseToolFrame(0, "", "", string(r)))
	}
	body.WriteString(sseFinish("tool_calls"))
	body.WriteString(sseUsage(471))
	body.WriteString("data: [DONE]\n\n")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Error("stream request missing SSE Accept header")
		}
		var request streamRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !request.Stream ||
			!request.StreamOptions.IncludeUsage || request.Thinking["type"] != "disabled" ||
			request.ToolChoice != "required" {
			t.Errorf("unexpected stream request: %+v %v", request, err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(body.String()))
	}))
	defer server.Close()

	client := New(server.URL, "fixture-key", "fixture-model", time.Second)
	extractor := NewArgumentTextExtractor()
	var deltas []TextDelta
	response, err := client.Stream(t.Context(), agent.Request{
		Messages:  []agent.Message{{Role: agent.RoleUser, Content: "测试"}},
		Tools:     []agent.Definition{{Name: "submit_answer", Parameters: json.RawMessage(`{"type":"object"}`)}},
		MaxOutput: 300,
	}, func(chunk Chunk) {
		if chunk.ArgumentsDelta != "" {
			deltas = append(deltas, extractor.Push(chunk.ArgumentsDelta)...)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	deltas = append(deltas, extractor.Close()...)

	var streamed string
	for _, delta := range deltas {
		if !delta.Done {
			streamed += delta.Text
		}
	}
	if streamed != answer {
		t.Fatalf("streamed %q, want %q", streamed, answer)
	}
	if response.FinishReason != "tool_calls" || response.TotalTokens != 471 ||
		len(response.Message.ToolCalls) != 1 {
		t.Fatalf("unexpected response: %+v", response)
	}
	call := response.Message.ToolCalls[0]
	var submitted struct {
		Issues []struct {
			Status string `json:"status"`
			Text   string `json:"text"`
		} `json:"issues"`
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &submitted); err != nil ||
		call.ID != "call_1" || call.Function.Name != "submit_answer" ||
		len(submitted.Issues) != 1 || submitted.Issues[0].Text != answer {
		t.Fatalf("reassembled call mismatch: %+v %v", call, err)
	}
}

func TestStreamRejectsTruncatedStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(sseToolFrame(0, "call_1", "submit_answer", "")))
	}))
	defer server.Close()
	client := New(server.URL, "fixture-key", "fixture-model", time.Second)
	if _, err := client.Stream(t.Context(), agent.Request{}, nil); err == nil {
		t.Fatal("accepted a stream that ended before completion")
	}
}

func TestInvalidStreamPreservesReportedUsageWithoutReturningTools(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(sseToolFrame(0, "call_1", "submit_answer", "")))
		_, _ = w.Write([]byte("data: {\"usage\":{\"total_tokens\":42}}\n\ndata: broken\n\n"))
	}))
	defer server.Close()
	client := New(server.URL, "fixture-key", "fixture-model", time.Second)
	response, err := client.Stream(t.Context(), agent.Request{}, nil)
	if err == nil || response.TotalTokens != 42 || len(response.Message.ToolCalls) != 0 {
		t.Fatalf("incomplete stream: response=%+v, error=%v", response, err)
	}
}

func TestStreamReturnsOnDoneBeforeConnectionCloses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sseFinish("stop") + "data: [DONE]\n\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	client := New(server.URL, "fixture-key", "fixture-model", time.Second)
	response, err := client.Stream(ctx, agent.Request{}, nil)
	if err != nil || response.FinishReason != "stop" {
		t.Fatalf("finished stream waited for the connection to close: response=%+v, error=%v", response, err)
	}
}

func TestStreamDispatchesOnceBeforeFirstChunk(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(sseFinish("stop") + "data: [DONE]\n\n"))
	}))
	defer server.Close()
	client := New(server.URL, "fixture-key", "fixture-model", time.Second)
	if _, err := client.Stream(t.Context(), agent.Request{}, nil); err == nil {
		t.Fatal("expected the first HTTP failure to reach the runner")
	}
	if calls.Load() != 1 {
		t.Fatalf("expected one dispatch per metered attempt, got %d calls", calls.Load())
	}
}

func TestStreamDoesNotRetryAfterChunksArrived(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		// 发了首片后直接断开，没有 finish / [DONE]
		_, _ = w.Write([]byte(sseToolFrame(0, "call_1", "submit_answer", "")))
	}))
	defer server.Close()
	client := New(server.URL, "fixture-key", "fixture-model", time.Second)
	if _, err := client.Stream(t.Context(), agent.Request{}, nil); err == nil {
		t.Fatal("accepted incomplete stream")
	}
	if calls.Load() != 1 {
		t.Fatalf("stream was retried after content arrived: %d calls", calls.Load())
	}
}

func TestStreamHonoursContextCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(": heartbeat\n\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	client := New(server.URL, "fixture-key", "fixture-model", time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := client.Stream(ctx, agent.Request{}, nil); err == nil {
		t.Fatal("expected context deadline error")
	}
	if time.Since(started) > time.Second {
		t.Fatal("stream did not honour context deadline")
	}
}
