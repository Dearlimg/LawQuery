// Package consultation 里的 stream.go 定义 SSE 增量事件协议。
//
// 协议对齐 Vercel AI SDK UI Message Stream / AG-UI / OpenAI Responses 的
// typed part 模型：统一 `data: {"type":...}` 帧，type 是唯一判别字段；
// 每个可增长的内容块都有 start → delta* → end 三段式生命周期，并用
// messageId / toolCallId / stepId 归属到各自的块，而不是靠全局序号重排。
//
// 与旧协议的关系：旧的 `event: progress/issue/result` 帧由 controller 继续
// 发出，保证既有客户端、幂等重放与测试契约不变；本文件的新 part 是叠加通道。
package consultation

import (
	"sync"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/status"
)

// typed part 类型名。命名与业界一致，便于前端按 type 分派。
const (
	PartStart               = "start"
	PartStartStep           = "start-step"
	PartFinishStep          = "finish-step"
	PartStatus              = "status"
	PartReasoningStart      = "reasoning-start"
	PartReasoningDelta      = "reasoning-delta"
	PartReasoningEnd        = "reasoning-end"
	PartTextStart           = "text-start"
	PartTextDelta           = "text-delta"
	PartTextEnd             = "text-end"
	PartToolInputStart      = "tool-input-start"
	PartToolInputDelta      = "tool-input-delta"
	PartToolInputAvailable  = "tool-input-available"
	PartToolOutputAvailable = "tool-output-available"
	PartSourceDocument      = "source-document"
	PartRetrievalStart      = "retrieval-start"
	PartRetrievalSummary    = "retrieval-summary"
	PartIssueMeta           = "issue-meta"
	PartCitation            = "citation"
	PartError               = "error"
	PartFinish              = "finish"
)

// 流模式：live 为真流式，degraded 为模型不支持流式时的事后分片，
// replay 为幂等重放（前端跳过动画直接落最终态）。
const (
	StreamModeLive     = "live"
	StreamModeDegraded = "degraded"
	StreamModeReplay   = "replay"
)

// 状态行取值。
const (
	StateRunning = "running"
	StateDone    = "done"
	StateFailed  = "failed"
	StateStopped = "stopped"
)

// Part 是统一事件载荷。所有字段平铺并 omitempty，输出与业界
// `data: {"type":"text-delta","id":"...","delta":"..."}` 形态一致。
// IssueIndex 用指针以区分争点 0 与「未指定」。
type Part struct {
	Type           string            `json:"type"`
	RunID          string            `json:"runId,omitempty"`
	Mode           string            `json:"mode,omitempty"`
	MessageID      string            `json:"messageId,omitempty"`
	StepID         string            `json:"stepId,omitempty"`
	ToolCallID     string            `json:"toolCallId,omitempty"`
	ReasoningID    string            `json:"reasoningId,omitempty"`
	SourceID       string            `json:"sourceId,omitempty"`
	QueryID        string            `json:"queryId,omitempty"`
	IssueIndex     *int              `json:"issueIndex,omitempty"`
	Delta          string            `json:"delta,omitempty"`
	ToolName       string            `json:"toolName,omitempty"`
	Input          any               `json:"input,omitempty"`
	Stage          string            `json:"stage,omitempty"`
	Label          string            `json:"label,omitempty"`
	State          string            `json:"state,omitempty"`
	Code           string            `json:"code,omitempty"`
	Message        string            `json:"message,omitempty"`
	StopReason     string            `json:"stopReason,omitempty"`
	DocumentType   string            `json:"documentType,omitempty"`
	Article        string            `json:"article,omitempty"`
	Title          string            `json:"title,omitempty"`
	Query          string            `json:"query,omitempty"`
	Hits           []Hit             `json:"hits,omitempty"`
	CitationIDs    []string          `json:"citationIds,omitempty"`
	CalculationIDs []string          `json:"calculationIds,omitempty"`
	Citations      []corpus.Citation `json:"citations,omitempty"`
	VerifiedOn     string            `json:"verifiedOn,omitempty"`
	DurationMS     int64             `json:"durationMs,omitempty"`
	Tokens         int               `json:"tokens,omitempty"`
	Replay         bool              `json:"replay,omitempty"`
	Fatal          bool              `json:"fatal,omitempty"`
}

// Hit 是检索命中的轻量来源摘要，不含原文摘录，避免把大段语料塞进事件流。
type Hit struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Article      string `json:"article,omitempty"`
	DocumentType string `json:"documentType,omitempty"`
}

// Emitter 保证事件 id 单调递增且与写出顺序严格一致。
// send 接收 (seq, part)：seq 写进 SSE 的 `id:` 帧，供 Last-Event-ID 重连；
// part 序列化为 `data:` 帧。send 在锁内调用，杜绝「seq 小却后写出」。
type Emitter struct {
	mu        sync.Mutex
	seq       int64
	runID     string
	messageID string
	enabled   bool
	send      func(int64, Part)
}

// NewEmitter 创建发射器。send 为 nil 时事件被静默丢弃，供非流式调用复用。
func NewEmitter(runID string, send func(int64, Part)) *Emitter {
	enabled := send != nil
	if send == nil {
		send = func(int64, Part) {}
	}
	return &Emitter{runID: runID, messageID: "m-" + runID, enabled: enabled, send: send}
}

// Enabled 报告是否真有消费者，避免非流式调用白做字符串拼接。
func (e *Emitter) Enabled() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.enabled
}

// MessageID 返回本轮答案块的统一关联 id。
func (e *Emitter) MessageID() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.messageID
}

// SetRunID 在 run_id 于编排内部确定后补齐追踪标识。
func (e *Emitter) SetRunID(id string) {
	e.mu.Lock()
	e.runID = id
	e.messageID = "m-" + id
	e.mu.Unlock()
}

// Seq 返回已发出的最大序号，供测试与收尾断言。
func (e *Emitter) Seq() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.seq
}

func (e *Emitter) Emit(part Part) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	if part.RunID == "" {
		part.RunID = e.runID
	}
	e.send(e.seq, part)
}

func (e *Emitter) Start(mode string, replay bool) {
	e.Emit(Part{Type: PartStart, Mode: mode, MessageID: e.MessageID(), Replay: replay,
		State: StateRunning, Label: "已接收请求"})
}

func (e *Emitter) Status(stage, label, state string) {
	e.Emit(Part{Type: PartStatus, Stage: stage, Label: label, State: state})
}

func (e *Emitter) StartStep(stepID, label string) {
	e.Emit(Part{Type: PartStartStep, StepID: stepID, Label: label, State: StateRunning})
}

func (e *Emitter) FinishStep(stepID string, duration time.Duration, tokens int) {
	e.Emit(Part{Type: PartFinishStep, StepID: stepID, State: StateDone,
		DurationMS: duration.Milliseconds(), Tokens: tokens})
}

func (e *Emitter) ReasoningStart(id string) {
	e.Emit(Part{Type: PartReasoningStart, ReasoningID: id, State: StateRunning})
}

func (e *Emitter) ReasoningDelta(id, delta string) {
	e.Emit(Part{Type: PartReasoningDelta, ReasoningID: id, Delta: delta})
}

func (e *Emitter) ReasoningEnd(id string, tokens int) {
	e.Emit(Part{Type: PartReasoningEnd, ReasoningID: id, State: StateDone, Tokens: tokens})
}

func (e *Emitter) TextStart(issueIndex int) {
	e.Emit(Part{Type: PartTextStart, MessageID: e.MessageID(), IssueIndex: &issueIndex})
}

func (e *Emitter) TextDelta(issueIndex int, delta string) {
	e.Emit(Part{Type: PartTextDelta, MessageID: e.MessageID(), IssueIndex: &issueIndex, Delta: delta})
}

func (e *Emitter) TextEnd(issueIndex int) {
	e.Emit(Part{Type: PartTextEnd, MessageID: e.MessageID(), IssueIndex: &issueIndex, State: StateDone})
}

func (e *Emitter) ToolInputStart(toolCallID, toolName string) {
	e.Emit(Part{Type: PartToolInputStart, ToolCallID: toolCallID, ToolName: toolName, State: StateRunning})
}

func (e *Emitter) ToolInputDelta(toolCallID, delta string) {
	e.Emit(Part{Type: PartToolInputDelta, ToolCallID: toolCallID, Delta: delta})
}

func (e *Emitter) ToolInputAvailable(toolCallID, toolName string, input any) {
	e.Emit(Part{Type: PartToolInputAvailable, ToolCallID: toolCallID, ToolName: toolName,
		Input: input, State: StateDone})
}

func (e *Emitter) ToolOutputAvailable(toolCallID, toolName string, code status.Code, duration time.Duration) {
	state := StateDone
	if code != status.OK {
		state = StateFailed
	}
	e.Emit(Part{Type: PartToolOutputAvailable, ToolCallID: toolCallID, ToolName: toolName,
		Code: string(code), State: state, DurationMS: duration.Milliseconds()})
}

func (e *Emitter) RetrievalStart(queryID, query string) {
	e.Emit(Part{Type: PartRetrievalStart, QueryID: queryID, Query: query, State: StateRunning})
}

func (e *Emitter) RetrievalSummary(queryID string, hits []Hit, duration time.Duration) {
	e.Emit(Part{Type: PartRetrievalSummary, QueryID: queryID, Hits: hits,
		State: StateDone, DurationMS: duration.Milliseconds()})
}

func (e *Emitter) SourceDocument(hit Hit) {
	e.Emit(Part{Type: PartSourceDocument, SourceID: hit.ID, Title: hit.Title,
		Article: hit.Article, DocumentType: hit.DocumentType})
}

func (e *Emitter) IssueMeta(issueIndex int, code status.Code, citationIDs, calculationIDs []string) {
	e.Emit(Part{Type: PartIssueMeta, IssueIndex: &issueIndex, Code: string(code),
		CitationIDs: citationIDs, CalculationIDs: calculationIDs})
}

func (e *Emitter) Citation(citations []corpus.Citation, verifiedOn string) {
	e.Emit(Part{Type: PartCitation, Citations: citations, VerifiedOn: verifiedOn})
}

func (e *Emitter) Error(code status.Code, message string, fatal bool) {
	e.Emit(Part{Type: PartError, Code: string(code), Message: message, Fatal: fatal})
}

func (e *Emitter) Finish(code status.Code, stopReason status.Code, tokens int, replay bool) {
	e.Emit(Part{Type: PartFinish, Code: string(code), StopReason: string(stopReason),
		Tokens: tokens, Replay: replay, State: StateDone})
}

// HitsFrom 把语料引用转成轻量命中摘要。
func HitsFrom(citations []corpus.Citation) []Hit {
	hits := make([]Hit, 0, len(citations))
	for _, citation := range citations {
		hits = append(hits, Hit{
			ID: citation.ID, Title: citation.Title, Article: citation.Article,
			DocumentType: citation.DocumentType,
		})
	}
	return hits
}

const defaultAnswerChunk = 18

// SplitAnswer 把一段答复拆成短片段：不切断 UTF-8 字符，优先在语义停顿处切分。
// 仅用于「模型不支持流式」的降级路径；所有片段拼接后与输入完全一致。
func SplitAnswer(text string, maxRunes int) []string {
	if text == "" {
		return nil
	}
	if maxRunes < 1 {
		maxRunes = defaultAnswerChunk
	}
	runes := []rune(text)
	chunks := make([]string, 0, len(runes)/maxRunes+1)
	for start := 0; start < len(runes); {
		end := min(start+maxRunes, len(runes))
		if end < len(runes) {
			if cut := lastBreak(runes[start:end]); cut > 0 {
				end = start + cut
			}
		}
		chunks = append(chunks, string(runes[start:end]))
		start = end
	}
	return chunks
}

func lastBreak(window []rune) int {
	for i := len(window) - 1; i > 0; i-- {
		switch window[i] {
		case '\n', '。', '；', '，', '、', '：', '！', '？', '.', ';', ',', ' ', '\t':
			return i + 1
		}
	}
	return 0
}

// EmitFallbackAnswer 在降级路径把已完成的答复按短片段回放。
// 这是呈现层伪流式，仅在模型不支持 stream:true 或幂等重放时使用。
func EmitFallbackAnswer(e *Emitter, result Result) {
	for index, item := range result.Issues {
		e.TextStart(index)
		for _, delta := range SplitAnswer(item.Text, defaultAnswerChunk) {
			e.TextDelta(index, delta)
		}
		e.TextEnd(index)
	}
}

// EmitResult 发出结果元数据与终态。答案正文不在这里发：
// 真流式路径下 text-delta 已在模型生成时逐字发出，降级路径由 EmitFallbackAnswer 负责。
func EmitResult(e *Emitter, result Result, code status.Code, tokens int, replay bool) {
	for index, item := range result.Issues {
		e.IssueMeta(index, item.Status, item.CitationIDs, nil)
	}
	if len(result.Citations) > 0 {
		verified := ""
		if result.VerifiedOn != nil {
			verified = *result.VerifiedOn
		}
		e.Citation(result.Citations, verified)
	}
	e.Finish(code, result.StopReason, tokens, replay)
}
