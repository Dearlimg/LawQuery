package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"LawQuery/internal/config"
	"LawQuery/internal/logic/agent"
	"LawQuery/pkg/deepseek"
)

const (
	probeMaxOutput = 300
	probePrompt    = "请调用 submit_answer 工具提交一个争点：status 为 answered，text 写一段约 60 字的中文建议说明未签书面劳动合同的二倍工资，citation_ids 为空数组。只调用工具。"
	probeToolArgs  = `{"type":"object","properties":{"issues":{"type":"array","items":{"type":"object","properties":{"status":{"type":"string"},"text":{"type":"string"},"citation_ids":{"type":"array","items":{"type":"string"}}},"required":["status","text","citation_ids"]}}},"required":["issues"]}`
)

type probeEvent struct {
	kind    string
	at      time.Duration
	payload string
}

// streamProbe 是「真流式链路」的可复现竖切片：
// mock 模式用本地 SSE 复刻真机 chunk；live 模式直接打真实模型。
// 两者共用同一套 Client.Stream + ArgumentTextExtractor，因此结果可对照、可证伪。
func streamProbe(ctx context.Context, live bool) error {
	// 探针是外部调用，必须有墙钟上限；生产链路由 agent.Limits.Timeout 约束。
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	endpoint, key, model := "", "probe-fixture-key", "probe-model"
	if live {
		cfg, err := config.LoadDeepSeek()
		if err != nil {
			return err
		}
		endpoint, key, model = cfg.URL, cfg.APIKey, cfg.Model
	} else {
		server := httptest.NewServer(http.HandlerFunc(mockStreamHandler))
		defer server.Close()
		endpoint = server.URL
	}

	client := deepseek.New(endpoint, key, model, 30*time.Second)
	extractor := deepseek.NewArgumentTextExtractor()
	start := time.Now()
	var events []probeEvent
	var streamed strings.Builder
	var chunks, textDeltas int
	var firstText time.Duration

	response, err := client.Stream(ctx, agent.Request{
		Messages:  []agent.Message{{Role: agent.RoleUser, Content: probePrompt}},
		Tools:     []agent.Definition{{Name: "submit_answer", Description: "提交最终答复", Parameters: json.RawMessage(probeToolArgs)}},
		MaxOutput: probeMaxOutput,
	}, func(chunk deepseek.Chunk) {
		chunks++
		at := time.Since(start)
		if chunk.Reasoning != "" {
			events = append(events, probeEvent{"reasoning-delta", at, preview(chunk.Reasoning, 24)})
		}
		if chunk.Content != "" {
			if firstText == 0 {
				firstText = at
			}
			events = append(events, probeEvent{"text-delta", at, chunk.Content})
		}
		if chunk.ToolCallID != "" {
			events = append(events, probeEvent{"tool-input-start", at, chunk.ToolName})
		}
		if chunk.ArgumentsDelta != "" {
			events = append(events, probeEvent{"tool-input-delta", at, preview(chunk.ArgumentsDelta, 10)})
			for _, delta := range extractor.Push(chunk.ArgumentsDelta) {
				if delta.Done {
					events = append(events, probeEvent{"text-end", at, fmt.Sprintf("issue=%d", delta.IssueIndex)})
					continue
				}
				if firstText == 0 {
					firstText = at
				}
				textDeltas++
				streamed.WriteString(delta.Text)
				events = append(events, probeEvent{"text-delta", at, delta.Text})
			}
		}
		if chunk.FinishReason != "" {
			events = append(events, probeEvent{"finish", at, chunk.FinishReason})
		}
	})
	if err != nil {
		return err
	}
	for _, delta := range extractor.Close() {
		if !delta.Done {
			streamed.WriteString(delta.Text)
		}
	}

	var finalText string
	if len(response.Message.ToolCalls) > 0 {
		var submitted struct {
			Issues []struct {
				Text string `json:"text"`
			} `json:"issues"`
		}
		if json.Unmarshal([]byte(response.Message.ToolCalls[0].Function.Arguments), &submitted) == nil &&
			len(submitted.Issues) > 0 {
			finalText = submitted.Issues[0].Text
		}
	}

	mode := "mock"
	if live {
		mode = "live"
	}
	fmt.Printf("MODE=%s MODEL=%s CHUNKS=%d EVENTS=%d TEXT_DELTAS=%d ELAPSED=%s FIRST_TEXT_AT=%s TOKENS=%d\n\n",
		mode, model, chunks, len(events), textDeltas, time.Since(start).Round(time.Millisecond),
		firstText.Round(time.Millisecond), response.TotalTokens)

	head := min(22, len(events))
	tail := min(10, len(events)-head)
	for _, event := range events[:head] {
		fmt.Printf("  +%-7s %-26s %s\n", event.at.Round(time.Millisecond), event.kind, event.payload)
	}
	if tail > 0 {
		fmt.Printf("  ... (%d events omitted) ...\n", len(events)-head-tail)
		for _, event := range events[len(events)-tail:] {
			fmt.Printf("  +%-7s %-26s %s\n", event.at.Round(time.Millisecond), event.kind, event.payload)
		}
	}
	fmt.Printf("\nSTREAMED_TEXT=%q\n", streamed.String())
	if streamed.String() != finalText || finalText == "" {
		return fmt.Errorf("consistency check failed: streamed=%q final=%q", streamed.String(), finalText)
	}
	fmt.Println("CONSISTENCY=OK (streamed text == final arguments text)")
	return nil
}

func preview(text string, limit int) string {
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

func sseData(value any) string {
	encoded, _ := json.Marshal(value)
	return "data: " + string(encoded) + "\n\n"
}

func toolFrame(index int, id, name, args string) string {
	call := map[string]any{"index": index, "function": map[string]any{"arguments": args}}
	if id != "" {
		call["id"] = id
		call["type"] = "function"
		call["function"] = map[string]any{"name": name, "arguments": args}
	}
	return sseData(map[string]any{
		"choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"tool_calls": []any{call}}, "finish_reason": nil,
		}},
	})
}

// mockStreamHandler 复刻真机观测到的形态：首片带 id/name，随后逐字符 arguments，
// 最后 finish_reason=tool_calls + 独立 usage chunk + [DONE]。
func mockStreamHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	const answer = "根据劳动合同法第八十二条，用人单位自用工之日起超过一个月不满一年未与劳动者订立书面劳动合同的，应当向劳动者每月支付二倍的工资。"
	args := `{"issues":[{"status":"answered","text":"` + answer + `","citation_ids":[]}]}`
	_, _ = fmt.Fprint(w, toolFrame(0, "call_probe_1", "submit_answer", ""))
	for _, r := range args {
		_, _ = fmt.Fprint(w, toolFrame(0, "", "", string(r)))
	}
	_, _ = fmt.Fprint(w, sseData(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
	}))
	_, _ = fmt.Fprint(w, sseData(map[string]any{
		"choices": []any{}, "usage": map[string]any{"total_tokens": 268},
	}))
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}
