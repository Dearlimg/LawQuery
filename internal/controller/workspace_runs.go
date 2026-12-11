package controller

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strconv"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/dao/workspace"
	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
	"github.com/gin-gonic/gin"
)

type snapshotPinner interface {
	Pin(context.Context) (corpus.Snapshot, error)
}

func (h *workspaceHTTP) submit(c *gin.Context) {
	input, code := readInput(c)
	if code != status.OK {
		respond(c, code, nil)
		return
	}
	key := c.GetHeader(idempotencyKey)
	if !validKey(key) {
		respond(c, status.BadRequest, nil)
		return
	}
	if h.service == nil {
		respond(c, status.ModelUnavailable, nil)
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), workspaceReadTimeout)
	defer cancel()
	who, subject, ok := h.authorize(c, ctx, false, true, false)
	if !ok {
		return
	}
	if who.UserID != 0 && input.ConversationID != "" && !numericID(input.ConversationID) {
		respond(c, status.NotFound, nil)
		return
	}
	if err := h.cache.Limit(ctx, "submit-ip", c.ClientIP(), maxRunsPerSource, rateWindow); err != nil {
		workspaceError(c, err)
		return
	}

	request, _ := json.Marshal(input)
	input = input.Redacted()
	keyDigest := h.cache.Request(subject, key)
	run := workspace.Run{
		ID: workspace.ID(), ConversationID: input.ConversationID, Digest: sha256.Sum256(request),
		Route: input.Mode, Deadline: time.Now().Add(h.timeout + workspaceRunGrace),
	}
	prepared := consultation.PreparedRun{ID: run.ID}
	if pinner, ok := h.service.(snapshotPinner); ok {
		prepared.Pinned = true
		prepared.Snapshot, prepared.PinError = pinner.Pin(ctx)
		if prepared.PinError == nil {
			run.SnapshotID = &prepared.Snapshot.ID
		}
	}
	var admission workspace.Admission
	var err error
	if who.UserID == 0 {
		admission, err = h.guest.Begin(ctx, subject, who.Expires, keyDigest, run, input.Display())
	} else {
		admission, err = h.account.Begin(ctx, who.UserID, keyDigest, run, input.Display())
	}
	cancel()
	if err != nil {
		workspaceError(c, err)
		return
	}
	stream := wantsConsultationStream(c.Request)
	if admission.Outcome != nil {
		if stream {
			startConsultationStream(c)
		}
		workspaceOutcome(c, stream, *admission.Outcome)
		return
	}

	run = admission.Run
	if who.UserID != 0 {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = h.cache.Release(ctx, subject, run)
		}()
	}
	if stream {
		startConsultationStream(c)
		writeConsultationProgress(c, consultation.ProgressAccepted)
	}
	outcome := h.execute(c, stream, who, subject, keyDigest, admission, input, prepared)
	outcome.Result.RunID, outcome.Result.ConversationID = run.ID, run.ConversationID
	persist, finish := context.WithTimeout(context.WithoutCancel(c.Request.Context()), workspaceFinishTime)
	defer finish()
	if who.UserID == 0 {
		outcome, err = h.guest.Finish(persist, subject, who.Expires, keyDigest, run.ID, outcome)
	} else {
		httpCode, _ := responseEnvelope(c, outcome.Code, outcome.Result)
		outcome, err = h.account.Finish(persist, who.UserID, keyDigest, run.ID, outcome, httpCode)
	}
	if err != nil {
		if stream {
			code := status.Unavailable
			if err == workspace.ErrMissing {
				code = status.NotFound
			}
			_, body := responseEnvelope(c, code, nil)
			c.SSEvent("result", body)
			c.Writer.Flush()
		} else {
			workspaceError(c, err)
		}
		return
	}
	workspaceOutcome(c, stream, outcome)
}

func (h *workspaceHTTP) execute(
	c *gin.Context, stream bool, who identity, subject string, key [32]byte,
	admission workspace.Admission, input consultation.Input, prepared consultation.PreparedRun,
) workspace.Outcome {
	var result consultation.Result
	result.Route, result.SnapshotID = input.Mode, admission.Run.SnapshotID
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		return workspace.Outcome{Code: status.RateLimited, Result: result}
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), h.timeout)
	defer cancel()
	running := func(ctx context.Context) (bool, error) {
		if who.UserID == 0 {
			return h.guest.Running(ctx, subject, key, admission.Run.ID)
		}
		return h.account.Running(ctx, who.UserID, key, admission.Run.ID)
	}
	active, err := running(ctx)
	if err != nil {
		return workspace.Outcome{Code: status.Unavailable, Result: result}
	}
	if !active {
		return workspace.Outcome{Code: status.OK, Result: result.AsCancelled()}
	}
	go watchRun(ctx, running, cancel)

	history := admission.View.Turns
	if len(history) > promptRecentTurns {
		history = history[len(history)-promptRecentTurns:]
	}
	if input.Mode == consultation.RouteAgent {
		prepared.Facts = olderFacts(admission.View.Facts, history)
		if who.UserID != 0 {
			convID, _ := strconv.ParseInt(admission.Run.ConversationID, 10, 64)
			memoryFacts, err := h.memories.loadContext(ctx, who.UserID, convID)
			if err != nil {
				return workspace.Outcome{Code: status.Unavailable, Result: result}
			}
			for _, item := range memoryFacts {
				prepared.Facts = append(prepared.Facts, consultation.Fact{MessageID: item.MessageID, Text: item.Text})
			}
		}
	}
	ctx = workspace.WithUsageScope(ctx, subject)
	ctx = consultation.WithPreparedRun(ctx, prepared)
	if stream {
		// 事件流同步写出：execute 仍在调用栈内，单 goroutine 写 ResponseWriter 安全。
		if eventSvc, ok := h.service.(eventConsultant); ok {
			emitter := consultation.NewEmitter("", func(seq int64, part consultation.Part) {
				writeConsultationPart(c, seq, part)
			})
			result, code := eventSvc.RunWithEvents(ctx, input, history, emitter)
			return workspace.Outcome{Code: code, Result: result}
		}
		if progressive, ok := h.service.(progressConsultant); ok {
			result, code := progressive.RunWithProgress(ctx, input, history, func(stage consultation.Progress) {
				writeConsultationProgress(c, stage)
			})
			return workspace.Outcome{Code: code, Result: result}
		}
	}
	result, code := h.service.Run(ctx, input, history)
	return workspace.Outcome{Code: code, Result: result}
}

func olderFacts(facts []consultation.Fact, recent []consultation.Turn) []consultation.Fact {
	latest := make(map[string]bool, len(recent))
	for _, turn := range recent {
		latest[turn.MessageID] = true
	}
	older := make([]consultation.Fact, 0, len(facts))
	for _, fact := range facts {
		if !latest[fact.MessageID] {
			older = append(older, fact)
		}
	}
	return older
}

func watchRun(ctx context.Context, running func(context.Context) (bool, error), stop context.CancelFunc) {
	ticker := time.NewTicker(stopPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			active, err := running(ctx)
			if err == nil && !active {
				stop()
				return
			}
		}
	}
}

func workspaceOutcome(c *gin.Context, stream bool, outcome workspace.Outcome) {
	if stream {
		writeConsultationResult(c, outcome.Code, outcome.Result)
		return
	}
	respond(c, outcome.Code, outcome.Result)
}

func (h *workspaceHTTP) cancel(c *gin.Context) {
	key := c.GetHeader(idempotencyKey)
	if !validKey(key) {
		respond(c, status.BadRequest, nil)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), workspaceReadTimeout)
	defer cancel()
	who, subject, ok := h.authorize(c, ctx, false, true, false)
	if !ok {
		return
	}
	digest := h.cache.Request(subject, key)
	var outcome *workspace.Outcome
	var err error
	if who.UserID == 0 {
		outcome, err = h.guest.Cancel(ctx, subject, who.Expires, digest)
	} else {
		outcome, err = h.account.Cancel(ctx, who.UserID, digest)
	}
	switch {
	case err != nil:
		workspaceError(c, err)
	case outcome == nil:
		respond(c, status.CancelRequested, nil)
	default:
		workspaceOutcome(c, false, *outcome)
	}
}
