package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
	"github.com/gin-gonic/gin"
)

const (
	consultationEventStream = "text/event-stream"
	streamVersionHeader     = "X-LawQuery-Stream"
	streamRetryMS           = 3000
	streamHeartbeat         = 15 * time.Second
	maxStreamFrames         = 512
)

// eventConsultant 是可选能力：服务支持 typed part 事件流。
// 未实现时 controller 回退到 progressConsultant / Run，旧行为完全不变。
type eventConsultant interface {
	RunWithEvents(context.Context, consultation.Input, []consultation.Turn, *consultation.Emitter) (consultation.Result, status.Code)
}

type streamOutcome struct {
	code   status.Code
	result consultation.Result
}

// streamFrame 是事件日志里的一条 typed part（seq 写进 SSE 的 id: 帧）。
type streamFrame struct {
	Seq  int64
	Part consultation.Part
}

// streamLog 是单轮咨询的内存事件日志，用于 Last-Event-ID 断线续流。
// 有界保存最近 maxStreamFrames 条；广播用一次性 channel，避免 goroutine 泄漏。
type streamLog struct {
	mu      sync.Mutex
	frames  []streamFrame
	head    int // 最旧帧的位置
	changed chan struct{}
	done    bool
	outcome *streamOutcome
}

func newStreamLog() *streamLog {
	return &streamLog{frames: make([]streamFrame, 0, 64)}
}

func (l *streamLog) Append(seq int64, part consultation.Part) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.done {
		return
	}
	frame := streamFrame{Seq: seq, Part: part}
	if len(l.frames) == maxStreamFrames {
		l.frames[l.head] = frame
		l.head = (l.head + 1) % maxStreamFrames
	} else {
		l.frames = append(l.frames, frame)
	}
	l.broadcast()
}

func (l *streamLog) MarkDone(out streamOutcome) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.done = true
	l.outcome = &out
	l.broadcast()
}

func (l *streamLog) Outcome() *streamOutcome {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.outcome
}

// Wait 必须在 After 之前调用：先注册等待者再取快照，才不会漏掉两者之间到达的新帧。
func (l *streamLog) Wait() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.changed == nil {
		l.changed = make(chan struct{})
		if l.done {
			close(l.changed)
		}
	}
	return l.changed
}

// After 返回序号大于 lastID 的帧快照，以及流是否已结束。
func (l *streamLog) After(lastID int64) ([]streamFrame, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Emitter 在锁内按序递增。通常仅最后一帧比游标新。
	n := len(l.frames)
	first := n
	for first > 0 && l.frames[(l.head+first-1)%n].Seq > lastID {
		first--
	}
	if first == n {
		return nil, l.done
	}
	start := (l.head + first) % n
	out := make([]streamFrame, n-first)
	copied := copy(out, l.frames[start:])
	copy(out[copied:], l.frames)
	return out, l.done
}

func (l *streamLog) broadcast() {
	if l.changed != nil {
		close(l.changed)
		l.changed = nil
	}
}

func wantsConsultationStream(request *http.Request) bool {
	for _, value := range request.Header.Values("Accept") {
		for entry := range strings.SplitSeq(value, ",") {
			media, params, err := mime.ParseMediaType(entry)
			if err != nil || media != consultationEventStream {
				continue
			}
			if params["q"] == "" {
				return true
			}
			quality, err := strconv.ParseFloat(params["q"], 64)
			if err == nil && quality > 0 && quality <= 1 {
				return true
			}
		}
	}
	return false
}

// lastEventID 读取断线重连游标。EventSource 用 Last-Event-ID 头，
// fetch 流用 query 参数（浏览器 fetch 不便自动带 SSE 重连头）。
func lastEventID(c *gin.Context) int64 {
	raw := c.GetHeader("Last-Event-ID")
	if raw == "" {
		raw = c.Query("last_event_id")
	}
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id < 0 {
		return 0
	}
	return id
}

func startConsultationStream(c *gin.Context) {
	c.Header("Content-Type", consultationEventStream+"; charset=utf-8")
	c.Header("Cache-Control", "no-store, no-transform")
	c.Header("X-Accel-Buffering", "no")
	c.Header(streamVersionHeader, "v1")
	c.Status(http.StatusOK)
}

// partWriter 写一条标准 SSE 帧：id: 供 Last-Event-ID 续流，
// data: 为统一 typed part JSON。首帧附带 retry:，让浏览器自动重连。
// 状态 part 额外补一条旧 `event: progress` 帧，兼容老客户端与既有测试。
// 每条连接独占编码缓冲区，写出后复用。Encoder 自带一行换行符。
func partWriter(c *gin.Context) func(int64, consultation.Part) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	return func(seq int64, part consultation.Part) {
		buf.Reset()
		buf.WriteString("id: ")
		buf.Write(strconv.AppendInt(buf.AvailableBuffer(), seq, 10))
		if seq == 1 {
			buf.WriteString("\nretry: ")
			buf.Write(strconv.AppendInt(buf.AvailableBuffer(), streamRetryMS, 10))
		}
		buf.WriteString("\ndata: ")
		if err := encoder.Encode(part); err != nil {
			return
		}
		buf.WriteByte('\n')
		_, _ = c.Writer.Write(buf.Bytes())
		if part.Type == consultation.PartStatus && part.Stage != "" {
			c.SSEvent("progress", struct {
				Stage string `json:"stage"`
			}{Stage: part.Stage})
		}
		c.Writer.Flush()
	}
}

func writeConsultationPing(c *gin.Context) {
	fmt.Fprint(c.Writer, ": ping\n\n")
	c.Writer.Flush()
}

func writeConsultationDone(c *gin.Context) {
	fmt.Fprint(c.Writer, "data: [DONE]\n\n")
	c.Writer.Flush()
}

// serveConsultationStream 是统一的「读事件日志 → 写 SSE」循环。
//
//   - 主连接：doneCh 收到最终结果时，先调用 onDone 并标记结束，
//     排空剩余帧后再发 result 和 [DONE]。
//   - 断线重连（doneCh 为 nil）：从 lastID 增量补发已记录 part，挂住连接
//     等待仍在进行的 run；日志结束时补发 result 帧与 [DONE]。
//
// 两种情况共用同一段代码，保证事件顺序、去重与终态语义完全一致。
func serveConsultationStream(
	c *gin.Context, log *streamLog, lastID int64,
	doneCh <-chan streamOutcome, onDone func(streamOutcome) streamOutcome,
) {
	writePart := partWriter(c)
	cursor := lastID
	if doneCh != nil {
		defer func() {
			// 原连接提前退出时唤醒已挂起的续传连接。
			if doneCh != nil {
				log.MarkDone(streamOutcome{code: status.OK, result: consultation.Result{}.AsCancelled()})
			}
		}()
	}
	ping := time.NewTicker(streamHeartbeat)
	defer ping.Stop()
	for {
		wait := log.Wait() // 先注册，避免与 After 之间漏帧
		frames, done := log.After(cursor)
		for _, frame := range frames {
			writePart(frame.Seq, frame.Part)
			cursor = frame.Seq
		}
		if done {
			if out := log.Outcome(); out != nil {
				writeConsultationResult(c, out.code, out.result)
			}
			writeConsultationDone(c)
			return
		}
		select {
		case out := <-doneCh:
			if onDone != nil {
				out = onDone(out)
			}
			log.MarkDone(out)

			doneCh = nil // 只消费一次；nil channel 在后续 select 中阻塞
		case <-wait:
		case <-ping.C:
			writeConsultationPing(c)
		case <-c.Request.Context().Done():
			return
		}
	}
}

func writeConsultationProgress(c *gin.Context, stage consultation.Progress) {
	c.SSEvent("progress", struct {
		Stage consultation.Progress `json:"stage"`
	}{Stage: stage})
	c.Writer.Flush()
}

func writeConsultationResult(c *gin.Context, code status.Code, result consultation.Result) {
	for _, issue := range result.Issues {
		c.SSEvent("issue", issue)
		c.Writer.Flush()
	}
	_, body := responseEnvelope(c, code, result)
	c.SSEvent("result", body)
	c.Writer.Flush()
}
