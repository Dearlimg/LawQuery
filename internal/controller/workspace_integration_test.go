package controller

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"LawQuery/internal/config"
	"LawQuery/internal/dao/workspace"
	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
	"LawQuery/migrations"
	"github.com/redis/go-redis/v9"
)

type m3Browser struct {
	client *http.Client
	base   string
	csrf   string
}

func (b *m3Browser) call(
	t *testing.T, method, path, key string, input any, code status.Code, output any,
) {
	t.Helper()
	var body []byte
	if input != nil {
		body, _ = json.Marshal(input)
	}
	req, err := http.NewRequest(method, b.base+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", b.csrf)
	req.Header.Set(idempotencyKey, key)
	res, err := b.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var response struct {
		Code status.Code
		Data json.RawMessage
	}
	if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
		t.Fatalf("%s %s: HTTP %d: %v", method, path, res.StatusCode, err)
	}
	if response.Code != code {
		t.Fatalf("%s %s: HTTP %d returned %q, want %q (%s)",
			method, path, res.StatusCode, response.Code, code, string(response.Data))
	}
	if output != nil {
		if err := json.Unmarshal(response.Data, output); err != nil {
			t.Fatal(err)
		}
	}
}

func (b *m3Browser) session(t *testing.T, method, endpoint, mode string, input any) {
	t.Helper()
	var session struct {
		Mode string
		CSRF string `json:"csrf_token"`
	}
	b.call(t, method, "/api/v1/auth/"+endpoint, "", input, status.OK, &session)
	if session.Mode != mode || session.CSRF == "" {
		t.Fatalf("wrong session: mode %q or no CSRF token", session.Mode)
	}
	b.csrf = session.CSRF
}

func TestM3WorkspaceIntegration(t *testing.T) {
	if os.Getenv("LAWQUERY_M3_INTEGRATION") != "1" {
		t.Skip("requires a disposable MySQL and Redis test environment")
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MySQL.Name != "lawquery_m3_test" || cfg.RedisDB != 13 {
		t.Fatal("use the isolated lawquery_m3_test database and Redis DB 13")
	}
	if err = migrations.MySQLUp(cfg.Databases); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("mysql", cfg.MySQLDSN(false))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	redisClient := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword, DB: cfg.RedisDB})
	defer redisClient.Close()
	cache, err := workspace.NewCache(t.Context(), db, redisClient)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	started := make(chan string, 2)
	done := make(chan struct{})
	defer close(done)
	service := consultFixture(func(ctx context.Context, input consultation.Input, _ []consultation.Turn) (consultation.Result, status.Code) {
		calls.Add(1)
		if input.Message == "模拟长运行" {
			started <- input.Message
			select {
			case <-ctx.Done():
			case <-done:
			}
		}
		return consultation.Result{
			Route: input.Mode, Status: status.NeedsClarification,
			Issues: []consultation.Issue{{Status: status.NeedsClarification, Text: "请补充日期。"}},
		}, status.OK
	})
	server := httptest.NewServer(New(Dependencies{}, WithConsultations(service), WithWorkspace(db, redisClient, cache, 6*time.Second)))
	defer server.Close()
	browser := func() *m3Browser {
		jar, _ := cookiejar.New(nil)
		return &m3Browser{client: &http.Client{Jar: jar, Timeout: 12 * time.Second}, base: server.URL}
	}
	alice, bob := browser(), browser()
	password := "example-long-password"
	credA := map[string]string{"username": "alice_" + workspace.ID()[:10], "password": password}
	credB := map[string]string{"username": "bob_" + workspace.ID()[:10], "password": password}
	for _, b := range []*m3Browser{alice, bob} {
		b.session(t, http.MethodGet, "session", "visitor", nil)
	}

	var current workspace.View
	alice.call(t, http.MethodGet, conversationPath, "", nil, status.OK, &current)
	guestID := current.ID
	badCSRF := *alice
	badCSRF.csrf = ""
	badCSRF.call(t, http.MethodPost, consultationPath, "guest", consultation.Input{Message: "测试"}, status.Forbidden, nil)
	alice.call(t, http.MethodPost, consultationPath, "guest", consultation.Input{Message: "匿名事项"}, status.OK, nil)
	alice.call(t, http.MethodDelete, conversationPath, "", nil, status.OK, &current)
	if current.ID == guestID || len(current.Turns) != 0 {
		t.Fatalf("guest clear retained old state: %+v", current)
	}
	alice.session(t, http.MethodGet, "session", "visitor", nil)
	for _, pair := range []struct {
		b *m3Browser
		c map[string]string
	}{{alice, credA}, {bob, credB}} {
		pair.b.call(t, http.MethodPost, "/api/v1/auth/register", "", pair.c, status.Code("created"), nil)
		pair.b.session(t, http.MethodPost, "login", "account", pair.c)
	}

	alice.call(t, http.MethodPost, conversationsPath, "", nil, status.OK, &current)
	issueID := current.ID
	request := consultation.Input{ConversationID: issueID, Message: "我于 2026-09-01 支付押金，联系方式 demo@example.com"}
	var initial, replay consultation.Result
	alice.call(t, http.MethodPost, consultationPath, "same", request, status.OK, &initial)
	replayCalls := calls.Load()
	alice.call(t, http.MethodPost, consultationPath, "same", request, status.OK, &replay)
	if initial.RunID != replay.RunID || calls.Load() != replayCalls {
		t.Fatal("idempotent request was not replayed")
	}
	changed := request
	changed.Message = "不同的提交"
	alice.call(t, http.MethodPost, consultationPath, "same", changed, status.IdempotencyConflict, nil)
	bob.call(t, http.MethodGet, conversationsPath+"/"+issueID, "", nil, status.NotFound, nil)
	bob.call(t, http.MethodDelete, conversationsPath+"/"+issueID, "", nil, status.NotFound, nil)
	bob.call(t, http.MethodPost, consultationPath, "same", request, status.NotFound, nil)

	alice.session(t, http.MethodPost, "logout", "visitor", nil)
	alice.session(t, http.MethodPost, "login", "account", credA)
	alice.call(t, http.MethodGet, conversationPath, "", nil, status.OK, &current)
	if current.ID != issueID || len(current.Turns) != 1 || current.Turns[0].MessageID == "" ||
		current.Turns[0].Message != "我于 2026-09-01 支付押金，联系方式 [已隐去]" {
		t.Fatalf("history did not survive re-login and redact input: %+v", current)
	}
	source := map[string]string{"conversation_id": issueID, "message_id": current.Turns[0].MessageID}
	var proposal struct{ ID, Text string }
	alice.call(t, http.MethodPost, "/api/v1/memory-proposals", "", source, status.OK, &proposal)
	var memory struct {
		ID, Text string
		Revision int
	}
	confirm := map[string]string{"proposal_id": proposal.ID}
	alice.call(t, http.MethodPost, "/api/v1/memories", "", confirm, status.OK, &memory)
	var replayMemory struct{ ID string }
	alice.call(t, http.MethodPost, "/api/v1/memories", "", confirm, status.OK, &replayMemory)
	if memory.ID == "" || replayMemory.ID != memory.ID {
		t.Fatal("confirm replay created another memory")
	}
	edit := map[string]any{"revision": memory.Revision, "text": "已核对：我于 2026-09-01 支付押金。"}
	alice.call(t, http.MethodPatch, "/api/v1/memories/"+memory.ID, "", edit, status.OK, nil)
	var ownList, otherList struct{ Items []json.RawMessage }
	alice.call(t, http.MethodGet, "/api/v1/memories?conversation_id="+issueID, "", nil, status.OK, &ownList)
	bob.call(t, http.MethodGet, "/api/v1/memories", "", nil, status.OK, &otherList)
	if len(ownList.Items) != 1 || len(otherList.Items) != 0 {
		t.Fatal("confirmed memory ownership incorrect")
	}

	// A second execution instance attempts to finish an already expired SQL run.
	prolonged := consultation.Input{ConversationID: issueID, Message: "模拟长运行"}
	second := httptest.NewServer(New(Dependencies{}, WithConsultations(service), WithWorkspace(db, redisClient, cache, 6*time.Second)))
	defer second.Close()
	otherInstance := *alice
	otherInstance.base = second.URL
	finished := make(chan consultation.Result, 1)
	go func() {
		defer func() { finished <- replay }()
		alice.call(t, http.MethodPost, consultationPath, "expired", prolonged, status.ConsultationTimeout, &replay)
	}()
	select {
	case <-started:
	case <-time.After(7 * time.Second):
		t.Fatal("recorded run never started")
	}
	if _, err := db.Exec(`UPDATE consultation_runs SET deadline_at = UTC_TIMESTAMP(6) - INTERVAL 1 SECOND
WHERE conversation_id = ? AND status = 'running'`, issueID); err != nil {
		t.Fatal(err)
	}
	var expired consultation.Result
	otherInstance.call(t, http.MethodPost, consultationPath, "expired", prolonged, status.ConsultationTimeout, &expired)
	later := <-finished
	if expired.RunID == "" || expired.RunID != later.RunID || expired.StopReason != status.Timeout {
		t.Fatalf("expired run did not converge: %+v, %+v", expired, later)
	}

	alice.call(t, http.MethodDelete, conversationsPath+"/"+issueID, "", nil, status.OK, nil)
	alice.call(t, http.MethodPost, consultationPath, "same", request, status.NotFound, nil)
	alice.call(t, http.MethodGet, "/api/v1/memories", "", nil, status.OK, &ownList)
	if len(ownList.Items) != 0 {
		t.Fatal("deleting a conversation retained its memory")
	}
}
