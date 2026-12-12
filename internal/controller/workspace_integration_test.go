package controller

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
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
	source string
}

func newM3Browser(base string) *m3Browser {
	jar, _ := cookiejar.New(nil)
	return &m3Browser{client: &http.Client{Jar: jar, Timeout: 15 * time.Second}, base: base}
}

func (b *m3Browser) call(
	t *testing.T, method, path, key string, input any, code status.Code, output any,
) {
	t.Helper()
	if err := b.request(method, path, key, input, code, output); err != nil {
		t.Fatal(err)
	}
}

func (b *m3Browser) request(method, path, key string, input any, code status.Code, output any) error {
	var body []byte
	if input != nil {
		body, _ = json.Marshal(input)
	}
	req, err := http.NewRequest(method, b.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", b.csrf)
	req.Header.Set(idempotencyKey, key)
	req.Header.Set("X-Test-Source", b.source)
	res, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var response struct {
		Code status.Code
		Data json.RawMessage
	}
	if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
		return fmt.Errorf("%s %s: HTTP %d: %w", method, path, res.StatusCode, err)
	}
	if response.Code != code || res.StatusCode != responses[code].HTTP {
		return fmt.Errorf("%s %s: HTTP %d returned %q, want %q (%s)",
			method, path, res.StatusCode, response.Code, code, string(response.Data))
	}
	if output != nil {
		return json.Unmarshal(response.Data, output)
	}
	return nil
}

type m3Session struct {
	Mode    string
	CSRF    string    `json:"csrf_token"`
	Expires time.Time `json:"expires_at"`
}

func (b *m3Browser) session(t *testing.T, method, endpoint, mode string, input any) m3Session {
	t.Helper()
	var session m3Session
	b.call(t, method, "/api/v1/auth/"+endpoint, "", input, status.OK, &session)
	if session.Mode != mode || session.CSRF == "" {
		t.Fatalf("wrong session: mode %q or no CSRF token", session.Mode)
	}
	b.csrf = session.CSRF
	return session
}

func (b *m3Browser) cookie(t *testing.T) *http.Cookie {
	t.Helper()
	base, err := url.Parse(b.base)
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range b.client.Jar.Cookies(base) {
		if cookie.Name == identityCookie {
			return cookie
		}
	}
	t.Fatal("identity cookie missing")
	return nil
}

func m3Dependencies(t *testing.T) (*sql.DB, *redis.Client, *workspace.Cache) {
	t.Helper()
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
	t.Cleanup(func() { _ = db.Close() })
	redisClient := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword, DB: cfg.RedisDB})
	t.Cleanup(func() { _ = redisClient.Close() })
	cache, err := workspace.NewCache(t.Context(), db, redisClient)
	if err != nil {
		t.Fatal(err)
	}
	return db, redisClient, cache
}

func m3Server(service Consultant, db *sql.DB, client *redis.Client, cache *workspace.Cache) *httptest.Server {
	router := New(Dependencies{}, WithConsultations(service), WithWorkspace(db, client, cache, 6*time.Second))
	source := "[2001:db8::" + workspace.ID()[:4] + "]:12345"
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = source
		if testSource := r.Header.Get("X-Test-Source"); testSource != "" {
			r.RemoteAddr = testSource
		}
		router.ServeHTTP(w, r)
	}))
}

func TestM3IdentityExpiryAndLimitsIntegration(t *testing.T) {
	db, client, cache := m3Dependencies(t)
	server := m3Server(nil, db, client, cache)
	defer server.Close()
	browser := newM3Browser(server.URL)
	ctx := t.Context()
	redisIdentity := func(b *m3Browser) string { return "lawquery:identity:" + b.cookie(t).Value }
	fixedExpiry := func(key string, value time.Time) {
		t.Helper()
		raw, err := client.Get(ctx, key).Bytes()
		if err != nil {
			t.Fatal(err)
		}
		var who identity
		if err := json.Unmarshal(raw, &who); err != nil {
			t.Fatal(err)
		}
		who.Expires = value
		raw, _ = json.Marshal(who)
		if err := client.Set(ctx, key, raw, time.Hour).Err(); err != nil {
			t.Fatal(err)
		}
	}
	assertTTL := func(key string, min, max time.Duration) {
		t.Helper()
		ttl, err := client.PTTL(ctx, key).Result()
		if err != nil || ttl < min || ttl > max {
			t.Fatalf("unexpected session TTL %s, want %s–%s, error %v", ttl, min, max, err)
		}
	}
	browser.call(t, http.MethodGet, conversationsPath, "", nil, status.Forbidden, nil)
	visitor := browser.session(t, http.MethodGet, "session", "visitor", nil)
	if remaining := time.Until(visitor.Expires); remaining < 119*time.Minute || remaining > 2*time.Hour {
		t.Fatalf("visitor fixed deadline is %s away", remaining)
	}
	visitorKey := redisIdentity(browser)
	assertTTL(visitorKey, 29*time.Minute, 30*time.Minute)
	if err := client.PExpire(ctx, visitorKey, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	renewed := browser.session(t, http.MethodGet, "session", "visitor", nil)
	if renewed != visitor {
		t.Fatal("a visit moved the fixed deadline or rotated the valid identity")
	}
	assertTTL(visitorKey, 29*time.Minute, 30*time.Minute)
	fixedExpiry(visitorKey, time.Now().Add(time.Minute))
	browser.session(t, http.MethodGet, "session", "visitor", nil)
	assertTTL(visitorKey, 55*time.Second, time.Minute)
	fixedExpiry(visitorKey, time.Now().Add(-time.Second))
	browser.session(t, http.MethodGet, "session", "visitor", nil)
	nextKey := redisIdentity(browser)
	if nextKey == visitorKey {
		t.Fatal("visitor reused past the fixed deadline")
	}
	if err := client.PExpire(ctx, nextKey, 0).Err(); err != nil {
		t.Fatal(err)
	}
	browser.session(t, http.MethodGet, "session", "visitor", nil)
	if redisIdentity(browser) == nextKey {
		t.Fatal("idle visitor was reused after Redis expiry")
	}

	cred := map[string]string{"username": "expiry_" + workspace.ID()[:12], "password": "example-long-password"}
	browser.call(t, http.MethodPost, "/api/v1/auth/register", "", cred, status.Created, nil)
	browser.call(t, http.MethodPost, "/api/v1/auth/register", "", cred, status.BadRequest, nil)
	wrong := map[string]string{"username": cred["username"], "password": "wrong-long-password"}
	browser.call(t, http.MethodPost, "/api/v1/auth/login", "", wrong, status.Forbidden, nil)
	account := browser.session(t, http.MethodPost, "login", "account", cred)
	if remaining := time.Until(account.Expires); remaining < 1439*time.Minute || remaining > 24*time.Hour {
		t.Fatalf("login fixed deadline is %s away", remaining)
	}
	badCSRF := *browser
	badCSRF.csrf = "wrong-csrf"
	badCSRF.call(t, http.MethodPost, conversationsPath, "", nil, status.Forbidden, nil)
	browser.call(t, http.MethodPost, conversationsPath, "", nil, status.OK, nil)
	if updated := browser.session(t, http.MethodGet, "session", "account", nil); updated != account {
		t.Fatal("account traffic moved the fixed deadline or rotated the valid identity")
	}
	assertTTL(redisIdentity(browser), 1439*time.Minute, 24*time.Hour)
	fixedExpiry(redisIdentity(browser), time.Now().Add(-time.Second))
	browser.call(t, http.MethodGet, conversationsPath, "", nil, status.Forbidden, nil)
	browser.session(t, http.MethodGet, "session", "visitor", nil)
	browser.session(t, http.MethodPost, "login", "account", cred)
	oldAccount := browser.cookie(t)
	oldCSRF := browser.csrf
	browser.session(t, http.MethodPost, "logout", "visitor", nil)
	revoked := newM3Browser(server.URL)
	base, _ := url.Parse(server.URL)
	revoked.client.Jar.SetCookies(base, []*http.Cookie{oldAccount})
	revoked.csrf = oldCSRF
	revoked.call(t, http.MethodGet, conversationsPath, "", nil, status.Forbidden, nil)

	t.Run("login source and account limits", func(t *testing.T) {
		sourcePrefix := "2001:db8:" + workspace.ID()[:4] + "::"
		browser.source = "[" + sourcePrefix + "1]:12345"
		absentUsername := "absent_" + workspace.ID()[:10]
		for i := 1; i <= 13; i++ {
			wrong["username"] = fmt.Sprintf("%s_%d", absentUsername, i)
			expected := status.Forbidden
			if i == 13 {
				expected = status.RateLimited
			}
			browser.call(t, http.MethodPost, "/api/v1/auth/login", "", wrong, expected, nil)
		}
		if err := client.PExpire(ctx, "lawquery:auth:source:"+sourcePrefix+"1", 0).Err(); err != nil {
			t.Fatal(err)
		}
		browser.call(t, http.MethodPost, "/api/v1/auth/login", "", wrong, status.Forbidden, nil)

		wrong["username"] = absentUsername
		for i := 1; i <= 13; i++ {
			browser.source = fmt.Sprintf("[%s%x]:12345", sourcePrefix, i+1)
			expected := status.Forbidden
			if i == 13 {
				expected = status.RateLimited
			}
			browser.call(t, http.MethodPost, "/api/v1/auth/login", "", wrong, expected, nil)
		}
		if err := client.PExpire(ctx, "lawquery:auth:account:"+absentUsername, 0).Err(); err != nil {
			t.Fatal(err)
		}
		browser.call(t, http.MethodPost, "/api/v1/auth/login", "", wrong, status.Forbidden, nil)
	})
}

func TestM3WorkspaceIntegration(t *testing.T) {
	db, redisClient, cache := m3Dependencies(t)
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
	server := m3Server(service, db, redisClient, cache)
	defer server.Close()
	alice, bob := newM3Browser(server.URL), newM3Browser(server.URL)
	password := "example-long-password"
	credA := map[string]string{"username": "alice_" + workspace.ID()[:10], "password": password}
	credB := map[string]string{"username": "bob_" + workspace.ID()[:10], "password": password}
	for _, b := range []*m3Browser{alice, bob} {
		b.session(t, http.MethodGet, "session", "visitor", nil)
	}

	var current workspace.View
	alice.call(t, http.MethodGet, conversationPath, "", nil, status.OK, &current)
	guestID := current.ID
	alice.call(t, http.MethodPost, cancelPath, "unknown", nil, status.NotFound, nil)
	badCSRF := *alice
	badCSRF.csrf = ""
	badCSRF.call(t, http.MethodPost, consultationPath, "guest", consultation.Input{Message: "测试"}, status.Forbidden, nil)
	alice.call(t, http.MethodPost, consultationPath, "guest", consultation.Input{Message: "匿名事项"}, status.OK, nil)
	const visitors = "/api/v1/visitor/conversations"
	alice.call(t, http.MethodPost, visitors, "", nil, status.OK, &current)
	if current.ID == guestID || len(current.Turns) != 0 {
		t.Fatal("new conversation inherited guest history")
	}
	secondID := current.ID
	alice.call(t, http.MethodPost, consultationPath, "guest-secondID", consultation.Input{ConversationID: secondID, Message: "第二事项"}, status.OK, nil)
	alice.call(t, http.MethodGet, visitors+"/"+guestID, "", nil, status.OK, &current)
	if len(current.Turns) != 1 || current.Turns[0].Message != "匿名事项" {
		t.Fatal("mixed visitor history")
	}
	alice.call(t, http.MethodPost, consultationPath, "guest-followup", consultation.Input{ConversationID: guestID, Message: "继续"}, status.OK, nil)
	alice.call(t, http.MethodDelete, visitors+"/"+secondID, "", nil, status.OK, &current)
	if current.ID != guestID || len(current.Turns) != 2 {
		t.Fatal("deletion affected another conversation")
	}
	alice.call(t, http.MethodGet, visitors+"/"+secondID, "", nil, status.NotFound, nil)
	alice.call(t, http.MethodDelete, conversationPath, "", nil, status.OK, &current)
	if current.ID == guestID || len(current.Turns) != 0 {
		t.Fatalf("guest clear retained old state: %+v", current)
	}
	alice.session(t, http.MethodGet, "session", "visitor", nil)
	alice.call(t, http.MethodPost, consultationPath, "guest-isolation", consultation.Input{Message: "匿名标记 731"}, status.OK, nil)
	for _, pair := range []struct {
		b *m3Browser
		c map[string]string
	}{{alice, credA}, {bob, credB}} {
		pair.b.call(t, http.MethodPost, "/api/v1/auth/register", "", pair.c, status.Code("created"), nil)
		pair.b.session(t, http.MethodPost, "login", "account", pair.c)
	}

	alice.call(t, http.MethodGet, conversationPath, "", nil, status.OK, &current)
	if current.ID != "" || len(current.Turns) != 0 {
		t.Fatalf("visitor history was merged into the account: %+v", current)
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
	bob.call(t, http.MethodPost, cancelPath, "same", nil, status.NotFound, nil)
	var ownHistory, otherHistory workspace.List
	alice.call(t, http.MethodGet, conversationsPath, "", nil, status.OK, &ownHistory)
	bob.call(t, http.MethodGet, conversationsPath, "", nil, status.OK, &otherHistory)
	if len(ownHistory.Items) != 1 || ownHistory.Items[0].ID != issueID || len(otherHistory.Items) != 0 {
		t.Fatal("conversation list did not isolate the accounts")
	}

	alice.session(t, http.MethodPost, "logout", "visitor", nil)
	alice.session(t, http.MethodPost, "login", "account", credA)
	alice.call(t, http.MethodGet, conversationPath, "", nil, status.OK, &current)
	if current.ID != issueID || len(current.Turns) != 1 || current.Turns[0].MessageID == "" ||
		current.Turns[0].Message != "我于 2026-09-01 支付押金，联系方式 [已隐去]" {
		t.Fatalf("history did not survive re-login and redact input: %+v", current)
	}
	source := map[string]string{"conversation_id": issueID, "message_id": current.Turns[0].MessageID}
	if len(current.Facts) != 1 || current.Facts[0].MessageID != current.Turns[0].MessageID {
		t.Fatal("persisted summary is missing the source message")
	}
	var user int64
	if err := db.QueryRowContext(t.Context(), "SELECT id FROM users WHERE username_key = ?", credA["username"]).Scan(&user); err != nil {
		t.Fatal(err)
	}
	var proposal, expiredProposal, pendingProposal struct{ ID, Text string }
	alice.call(t, http.MethodPost, "/api/v1/memory-proposals", "", source, status.OK, &expiredProposal)
	key := proposalKey(accountMemorySubject(user), expiredProposal.ID)
	if ttl, err := redisClient.PTTL(t.Context(), key).Result(); err != nil || ttl < 9*time.Minute || ttl > 10*time.Minute {
		t.Fatalf("unexpected proposal TTL %s, error %v", ttl, err)
	}
	if err := redisClient.PExpire(t.Context(), key, 0).Err(); err != nil {
		t.Fatal(err)
	}
	alice.call(t, http.MethodPost, "/api/v1/memories", "", map[string]string{
		"proposal_id": expiredProposal.ID,
	}, status.NotFound, nil)
	alice.call(t, http.MethodPost, "/api/v1/memory-proposals", "", source, status.OK, &proposal)
	var onlyOwn, onlyOther struct{ Items []memoryItem }
	alice.call(t, http.MethodGet, "/api/v1/memories", "", nil, status.OK, &onlyOwn)
	if len(onlyOwn.Items) != 0 {
		t.Fatal("unconfirmed proposal entered the memory list")
	}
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
	const editA, editB = "已核对：我于 2026-09-01 支付押金。", "修订：我于 2026-09-01 支付押金。"
	memoryPath := "/api/v1/memories/" + memory.ID
	edit := func(text string) error {
		return alice.request(http.MethodPatch, memoryPath, "", map[string]any{
			"revision": memory.Revision, "text": text,
		}, status.OK, nil)
	}
	firstEdit := make(chan error, 1)
	go func() { firstEdit <- edit(editA) }()
	errB := edit(editB)
	errA := <-firstEdit
	loser, expectedText := errB, editA
	if errA != nil {
		loser, expectedText = errA, editB
	}
	if (errA == nil) == (errB == nil) || !strings.Contains(loser.Error(), `409 returned "idempotency_conflict"`) {
		t.Fatalf("expected a single successful edit and a revision conflict: %v, %v", errA, errB)
	}
	alice.call(t, http.MethodGet, "/api/v1/memories?conversation_id="+issueID, "", nil, status.OK, &onlyOwn)
	bob.call(t, http.MethodGet, "/api/v1/memories", "", nil, status.OK, &onlyOther)
	if len(onlyOwn.Items) != 1 || len(onlyOther.Items) != 0 {
		t.Fatal("confirmed memory ownership incorrect")
	}
	edited := onlyOwn.Items[0]
	if edited.Text != expectedText || edited.Revision != int64(memory.Revision)+1 {
		t.Fatalf("losing edit affected the stored memory: %+v", edited)
	}
	alice.call(t, http.MethodDelete, memoryPath, "", map[string]any{"revision": edited.Revision}, status.OK, nil)
	alice.call(t, http.MethodGet, "/api/v1/memories", "", nil, status.OK, &onlyOwn)
	if len(onlyOwn.Items) != 0 {
		t.Fatal("deleted memory still appeared in the list")
	}
	alice.call(t, http.MethodPost, "/api/v1/memory-proposals", "", source, status.OK, &proposal)
	alice.call(t, http.MethodPost, "/api/v1/memories", "", map[string]string{"proposal_id": proposal.ID}, status.OK, nil)
	alice.call(t, http.MethodPost, "/api/v1/memory-proposals", "", source, status.OK, &pendingProposal)

	// A second execution instance attempts to finish an already expired SQL run.
	prolonged := consultation.Input{ConversationID: issueID, Message: "模拟长运行"}
	second := m3Server(service, db, redisClient, cache)
	defer second.Close()
	otherInstance := *alice
	otherInstance.base = second.URL
	finished := make(chan error, 1)
	go func() {
		finished <- alice.request(http.MethodPost, consultationPath, "expired", prolonged, status.ConsultationTimeout, &replay)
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
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if expired.RunID == "" || expired.RunID != replay.RunID || expired.StopReason != status.Timeout {
		t.Fatalf("expired run did not converge: %+v, %+v", expired, replay)
	}

	alice.call(t, http.MethodDelete, conversationsPath+"/"+issueID, "", nil, status.OK, nil)
	alice.call(t, http.MethodGet, conversationsPath+"/"+issueID, "", nil, status.NotFound, nil)
	alice.call(t, http.MethodGet, conversationsPath, "", nil, status.OK, &ownHistory)
	if len(ownHistory.Items) != 0 {
		t.Fatal("deleted conversation remained visible in the list")
	}
	alice.call(t, http.MethodPost, consultationPath, "same", request, status.NotFound, nil)
	alice.call(t, http.MethodGet, "/api/v1/memories", "", nil, status.OK, &onlyOwn)
	alice.call(t, http.MethodPost, "/api/v1/memories", "", map[string]string{
		"proposal_id": pendingProposal.ID,
	}, status.NotFound, nil)
	if len(onlyOwn.Items) != 0 {
		t.Fatal("deleting a conversation retained its memory")
	}
}
