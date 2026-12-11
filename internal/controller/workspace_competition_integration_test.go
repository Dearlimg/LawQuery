package controller

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"LawQuery/internal/dao/workspace"
	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
)

func TestM3RunCompetitionIntegration(t *testing.T) {
	db, client, cache := m3Dependencies(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{}, 1)
	var calls atomic.Int32
	service := consultFixture(func(ctx context.Context, input consultation.Input, _ []consultation.Turn) (consultation.Result, status.Code) {
		calls.Add(1)
		if strings.HasPrefix(input.Message, "阻塞") {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return consultation.Result{Route: input.Mode, Status: status.NeedsClarification}, status.OK
	})
	first, second := m3Server(service, db, client, cache), m3Server(service, db, client, cache)
	t.Cleanup(first.Close)
	t.Cleanup(second.Close)
	browser := newM3Browser(first.URL)
	browser.session(t, http.MethodGet, "session", "visitor", nil)
	creds := map[string]string{"username": "race_" + workspace.ID()[:12], "password": "example-long-password"}
	browser.call(t, http.MethodPost, "/api/v1/auth/register", "", creds, status.Created, nil)
	browser.session(t, http.MethodPost, "login", "account", creds)
	other := *browser
	other.base = second.URL

	var view workspace.View
	browser.call(t, http.MethodPost, conversationsPath, "", nil, status.OK, &view)
	id := view.ID
	consult := func(message string) consultation.Input {
		return consultation.Input{ConversationID: id, Message: message}
	}
	start := func(key string, input consultation.Input, code status.Code, result *consultation.Result) <-chan error {
		t.Helper()
		// result 为 nil 时必须传无类型 nil，避免 typed-nil 指针进入 any 后仍触发 Unmarshal
		var output any
		if result != nil {
			output = result
		}
		wait := make(chan error, 1)
		go func() {
			wait <- browser.request(http.MethodPost, consultationPath, key, input, code, output)
		}()
		select {
		case <-started:
		case err := <-wait:
			t.Fatalf("request finished before reaching the model: %v", err)
		case <-time.After(8 * time.Second):
			t.Fatal("model was not called")
		}
		return wait
	}
	input := consult("阻塞，停止先到达")
	var stopped consultation.Result
	wait := start("stop-wins", input, status.OK, &stopped)
	other.call(t, http.MethodPost, consultationPath, "stop-wins", input, status.RunInProgress, nil)
	var runState string
	var revision, currentRevision, deadlineSeconds int64
	if err := db.QueryRowContext(t.Context(), `
SELECT r.status, r.conversation_revision, c.revision, TIMESTAMPDIFF(SECOND,UTC_TIMESTAMP(6),r.deadline_at)
FROM consultation_runs r JOIN conversations c ON c.id=r.conversation_id WHERE c.id=?`,
		id).Scan(&runState, &revision, &currentRevision, &deadlineSeconds); err != nil {
		t.Fatal(err)
	}
	if runState != "running" || revision != currentRevision || deadlineSeconds <= 0 {
		t.Fatalf("invalid admitted run: %s, revision %d, remaining %ds", runState, revision, deadlineSeconds)
	}
	other.call(t, http.MethodPost, cancelPath, "stop-wins", nil, status.CancelRequested, nil)
	release <- struct{}{}
	if err := <-wait; err != nil {
		t.Fatal(err)
	}
	var replay consultation.Result
	other.call(t, http.MethodPost, consultationPath, "stop-wins", input, status.OK, &replay)
	if stopped.RunID == "" || stopped.RunID != replay.RunID || replay.StopReason != status.UserCancelled || calls.Load() != 1 {
		t.Fatal("two executors or late completion changed the cancellation")
	}
	var runs, messages int
	if err := db.QueryRowContext(t.Context(), `
SELECT (SELECT COUNT(*) FROM consultation_runs WHERE conversation_id=?),
       (SELECT COUNT(*) FROM messages WHERE conversation_id=?)`, id, id).Scan(&runs, &messages); err != nil {
		t.Fatal(err)
	}
	if runs != 1 || messages != 2 {
		t.Fatalf("duplicate admission produced %d runs and %d messages", runs, messages)
	}

	var completed consultation.Result
	browser.call(t, http.MethodPost, consultationPath, "complete-wins", consult("先完成"), status.OK, &completed)
	other.call(t, http.MethodPost, cancelPath, "complete-wins", nil, status.OK, &replay)
	if completed.RunID != replay.RunID || replay.Status != status.NeedsClarification {
		t.Fatal("late cancellation replaced a completed response")
	}

	input = consult("阻塞，会话先被删除")
	wait = start("delete-wins", input, status.NotFound, nil)
	other.call(t, http.MethodDelete, conversationsPath+"/"+id, "", nil, status.OK, nil)
	release <- struct{}{}
	if err := <-wait; err != nil {
		t.Fatal(err)
	}
	other.call(t, http.MethodPost, consultationPath, "delete-wins", input, status.NotFound, nil)
	other.call(t, http.MethodPost, cancelPath, "delete-wins", nil, status.NotFound, nil)
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM messages WHERE conversation_id=?", id).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if messages != 0 {
		t.Fatalf("late completion wrote %d messages after deletion", messages)
	}
}
