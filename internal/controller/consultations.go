package controller

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
	"github.com/gin-gonic/gin"
)

const (
	conversationPath = "/api/v1/conversations/current"
	consultationPath = "/api/v1/consultations"
	cancelPath       = consultationPath + "/cancel"
	sessionCookie    = "lawquery_visitor"
	idempotencyKey   = "Idempotency-Key"

	requestBodyBytes  = 16 << 10
	requestKeyLength  = 128
	sessionIdle       = 30 * time.Minute
	sessionLifetime   = 2 * time.Hour
	maxSessions       = 128
	maxSessionRuns    = 24
	maxVisibleTurns   = 12
	maxConcurrentRuns = 8
	maxRunsPerSource  = 12
	maxRateSources    = maxSessions * 4
	rateWindow        = time.Minute
)

var requestKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

type Consultant interface {
	Run(context.Context, consultation.Input, []consultation.Turn) (consultation.Result, status.Code)
}

type progressConsultant interface {
	RunWithProgress(context.Context, consultation.Input, []consultation.Turn, func(consultation.Progress)) (consultation.Result, status.Code)
}

type Options struct {
	Consultant   Consultant
	SecureCookie bool
	workspace    *workspaceConfig
}

type Option func(*Options)

func WithConsultations(value Consultant) Option {
	return func(options *Options) { options.Consultant = value }
}

func WithSecureCookie(enabled bool) Option {
	return func(options *Options) { options.SecureCookie = enabled }
}

type session struct {
	Created time.Time
	Seen    time.Time
	Turns   []consultation.Turn
	ByKey   map[string]*runRecord
	Active  *runRecord
}

type runRecord struct {
	Digest     [sha256.Size]byte
	Cancel     context.CancelFunc
	Cancelling bool
	Done       bool
	Code       status.Code
	Result     consultation.Result
	Stream     *streamLog // 事件日志，供 Last-Event-ID 断线续流
}

type conversationView struct {
	ID    string              `json:"id"`
	Turns []consultation.Turn `json:"turns"`
}

type sourceUsage struct {
	Until time.Time
	Calls int
}

type conversations struct {
	sync.Mutex
	sessions map[string]*session
	sources  map[string]sourceUsage
	running  int
	service  Consultant
	secure   bool
}

func registerConsultations(router *gin.Engine, options Options) {
	handler := &conversations{
		sessions: make(map[string]*session),
		sources:  make(map[string]sourceUsage),
		service:  options.Consultant, secure: options.SecureCookie,
	}
	checkOrigin := checkSameOrigin()
	router.GET(conversationPath, handler.current)
	router.DELETE(conversationPath, checkOrigin, handler.clear)
	router.POST(consultationPath, checkOrigin, handler.submit)
	router.POST(cancelPath, checkOrigin, handler.cancel)
}

func checkSameOrigin() gin.HandlerFunc {
	sameOrigin := http.NewCrossOriginProtection()
	return func(c *gin.Context) {
		if err := sameOrigin.Check(c.Request); err != nil {
			c.Abort()
			respond(c, status.Forbidden, nil)
			return
		}
		c.Next()
	}
}

func (h *conversations) prune(now time.Time) {
	for id, value := range h.sessions {
		if value.Active == nil && (now.Sub(value.Seen) >= sessionIdle || now.Sub(value.Created) >= sessionLifetime) {
			delete(h.sessions, id)
		}
	}
	for source, usage := range h.sources {
		if !now.Before(usage.Until) {
			delete(h.sources, source)
		}
	}
}

func (h *conversations) startSession(now time.Time) (string, *session) {
	if len(h.sessions) >= maxSessions {
		return "", nil
	}
	id := rand.Text()
	value := &session{Created: now, Seen: now, Turns: []consultation.Turn{}, ByKey: make(map[string]*runRecord)}
	h.sessions[id] = value
	return id, value
}

func visitorID(c *gin.Context) string {
	id, _ := c.Cookie(sessionCookie)
	return id
}

func (h *conversations) cookie(c *gin.Context, id string) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: sessionCookie, Value: id, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: h.secure || c.Request.TLS != nil,
	})
}

func (h *conversations) current(c *gin.Context) {
	now := time.Now()
	id := visitorID(c)
	h.Lock()
	h.prune(now)
	value := h.sessions[id]
	if value == nil {
		id, value = h.startSession(now)
	}
	if value == nil {
		h.Unlock()
		limit(c)
		return
	}
	value.Seen = now
	view := conversationView{ID: id, Turns: append([]consultation.Turn{}, value.Turns...)}
	h.Unlock()

	h.cookie(c, id)
	respond(c, status.OK, view)
}

func (h *conversations) clear(c *gin.Context) {
	oldID := visitorID(c)
	now := time.Now()
	h.Lock()
	h.prune(now)
	if value := h.sessions[oldID]; value != nil {
		delete(h.sessions, oldID)
		if value.Active != nil {
			value.Active.Cancel()
		}
	}
	id, value := h.startSession(now)
	h.Unlock()
	if value == nil {
		limit(c)
		return
	}
	h.cookie(c, id)
	respond(c, status.OK, conversationView{ID: id, Turns: []consultation.Turn{}})
}

func (h *conversations) submit(c *gin.Context) {
	input, code := readInput(c)
	key := c.GetHeader(idempotencyKey)
	if code != status.OK {
		respond(c, code, nil)
		return
	}
	if !validKey(key) {
		respond(c, status.BadRequest, nil)
		return
	}
	if h.service == nil {
		respond(c, status.ModelUnavailable, nil)
		return
	}
	digestInput, _ := json.Marshal(input)
	digest := sha256.Sum256(digestInput)
	stream := wantsConsultationStream(c.Request)
	lastID := lastEventID(c)

	now := time.Now()
	id := visitorID(c)
	h.Lock()
	h.prune(now)
	value := h.sessions[id]
	if value == nil {
		h.Unlock()
		respond(c, status.NotFound, nil)
		return
	}
	value.Seen = now
	if existing := value.ByKey[key]; existing != nil {
		code, result := replay(existing, digest)
		h.Unlock()
		// 断线重连：带 Last-Event-ID 时从事件日志增量补发；
		// run 仍在进行也能挂住连接等待后续 part，不会重跑咨询。
		if stream && lastID > 0 && existing.Stream != nil {
			startConsultationStream(c)
			serveConsultationStream(c, existing.Stream, lastID, nil, nil)
			return
		}
		if stream && result != nil {
			startConsultationStream(c)
			writeConsultationResult(c, code, *result)
			return
		}
		respond(c, code, result)
		return
	}
	if value.Active != nil {
		h.Unlock()
		respond(c, status.RunInProgress, nil)
		return
	}
	if len(value.ByKey) >= maxSessionRuns || h.running >= maxConcurrentRuns || !h.allow(c.ClientIP(), now) {
		h.Unlock()
		limit(c)
		return
	}

	ctx, cancel := context.WithCancel(c.Request.Context())
	entry := &runRecord{Digest: digest, Cancel: cancel}
	value.Active = entry
	value.ByKey[key] = entry
	h.running++
	history := append([]consultation.Turn{}, value.Turns...)
	h.Unlock()

	defer func() {
		cancel()
		h.Lock()
		defer h.Unlock()
		h.running--
		if !entry.Done {
			delete(value.ByKey, key)
			value.Active = nil
		}
	}()

	input = input.Redacted()
	var result consultation.Result
	if stream {
		startConsultationStream(c)
		writeConsultationProgress(c, consultation.ProgressAccepted)
	}

	// 新路径：服务支持事件流时，Run 在后台执行，emitter 只写事件日志；
	// 主 goroutine 统一从日志读帧并写 SSE，因此断线重连可以增量补发，
	// 也不会出现多个 goroutine 同时写 gin.ResponseWriter。
	if eventSvc, ok := h.service.(eventConsultant); ok && stream {
		log := newStreamLog()
		h.Lock()
		entry.Stream = log
		h.Unlock()
		emitter := consultation.NewEmitter("", func(seq int64, part consultation.Part) {
			log.Append(seq, part)
		})
		doneCh := make(chan streamOutcome, 1)
		go func() {
			r, cd := eventSvc.RunWithEvents(ctx, input, history, emitter)
			r.ConversationID = id
			doneCh <- streamOutcome{code: cd, result: r}
		}()
		onDone := func(out streamOutcome) streamOutcome {
			h.Lock()
			defer h.Unlock()
			if entry.Cancelling && out.result.Status != status.Cancelled {
				out.result = out.result.AsCancelled()
				out.code = status.OK
			}
			entry.Result, entry.Code, entry.Done = out.result, out.code, true
			value.Active = nil
			value.Seen = time.Now()
			if h.sessions[id] == value {
				value.Turns = append(value.Turns, consultation.Turn{Message: input.Display(), Result: out.result})
				if len(value.Turns) > maxVisibleTurns {
					value.Turns = append([]consultation.Turn{}, value.Turns[len(value.Turns)-maxVisibleTurns:]...)
				}
			}
			return out
		}
		serveConsultationStream(c, log, 0, doneCh, onDone)
		return
	}

	// 旧路径：无事件能力的服务（含测试替身），行为完全不变。
	progressive, supportsProgress := h.service.(progressConsultant)
	if stream && supportsProgress {
		result, code = progressive.RunWithProgress(ctx, input, history, func(stage consultation.Progress) {
			writeConsultationProgress(c, stage)
		})
	} else {
		result, code = h.service.Run(ctx, input, history)
	}
	result.ConversationID = id

	h.Lock()
	if entry.Cancelling && result.Status != status.Cancelled {
		result = result.AsCancelled()
		code = status.OK
	}
	entry.Result, entry.Code, entry.Done = result, code, true
	value.Active = nil
	value.Seen = time.Now()
	if h.sessions[id] == value {
		value.Turns = append(value.Turns, consultation.Turn{Message: input.Display(), Result: result})
		if len(value.Turns) > maxVisibleTurns {
			value.Turns = append([]consultation.Turn{}, value.Turns[len(value.Turns)-maxVisibleTurns:]...)
		}
	}
	h.Unlock()
	if stream {
		writeConsultationResult(c, code, result)
		return
	}
	respond(c, code, result)
}

func (h *conversations) allow(source string, now time.Time) bool {
	usage, exists := h.sources[source]
	if !exists {
		if len(h.sources) >= maxRateSources {
			return false
		}
		usage.Until = now.Add(rateWindow)
	}
	if usage.Calls >= maxRunsPerSource {
		return false
	}
	usage.Calls++
	h.sources[source] = usage
	return true
}

func (h *conversations) cancel(c *gin.Context) {
	key := c.GetHeader(idempotencyKey)
	if !validKey(key) {
		respond(c, status.BadRequest, nil)
		return
	}
	now := time.Now()
	h.Lock()
	h.prune(now)
	value := h.sessions[visitorID(c)]
	if value == nil || value.ByKey[key] == nil {
		h.Unlock()
		respond(c, status.NotFound, nil)
		return
	}
	value.Seen = now
	entry := value.ByKey[key]
	if entry.Done {
		code, result := entry.Code, entry.Result
		h.Unlock()
		respond(c, code, result)
		return
	}
	entry.Cancelling = true
	entry.Cancel()
	h.Unlock()
	respond(c, status.CancelRequested, nil)
}

func limit(c *gin.Context) {
	c.Header("Retry-After", strconv.Itoa(int(rateWindow.Seconds())))
	respond(c, status.RateLimited, nil)
}

func validKey(key string) bool {
	return len(key) <= requestKeyLength && requestKeyPattern.MatchString(key)
}

func replay(entry *runRecord, digest [sha256.Size]byte) (status.Code, *consultation.Result) {
	switch {
	case entry.Digest != digest:
		return status.IdempotencyConflict, nil
	case !entry.Done:
		return status.RunInProgress, nil
	default:
		return entry.Code, &entry.Result
	}
}

func readInput(c *gin.Context) (consultation.Input, status.Code) {
	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return consultation.Input{}, status.UnsupportedMedia
	}
	if c.Request.ContentLength > requestBodyBytes {
		return consultation.Input{}, status.PayloadTooLarge
	}

	var input consultation.Input
	body := http.MaxBytesReader(c.Writer, c.Request.Body, requestBodyBytes)
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&input); err == nil {
		if err = decoder.Decode(new(any)); err == io.EOF {
			normalized, valid := input.Normalize()
			if valid {
				return normalized, status.OK
			}
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return consultation.Input{}, status.PayloadTooLarge
	}
	return consultation.Input{}, status.BadRequest
}
