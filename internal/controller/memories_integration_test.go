package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"LawQuery/internal/dao/workspace"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
)

func TestM3AccountMemoryIntegration(t *testing.T) {
	db, redis, cache := m3Dependencies(t)
	const (
		path      = "/api/v1/memories"
		proposals = "/api/v1/memory-proposals"
		first     = "以后请详细解释"
		second    = "以后只说重点"
		secret    = "本案押金八百元"
	)
	requests := make(chan string, 1)
	model := m3ModelFunc(func(_ context.Context, r agent.Request) (agent.Response, error) {
		raw, _ := json.Marshal(r.Messages)
		requests <- string(raw)
		return agent.Response{TotalTokens: 32, Message: agent.Message{
			Role: agent.RoleAssistant, ToolCalls: []agent.Call{{ID: "done", Type: agent.FunctionType,
				Function: agent.Function{Name: "submit_answer", Arguments: `{"issues":[{"status":"needs_clarification","text":"请补充情况。","citation_ids":[]}]}`},
			}},
		}}, nil
	})
	service := consultation.New(model, m3ExactCorpus{}, agent.DefaultLimits(), nil)
	// Leave the synthetic snapshot out of the SQL release foreign key.
	server := m3Server(consultFixture(service.Run), db, redis, cache)
	defer server.Close()
	alice, bob := newM3Browser(server.URL), newM3Browser(server.URL)
	register := func(b *m3Browser) map[string]string {
		b.session(t, http.MethodGet, "session", "visitor", nil)
		b.call(t, http.MethodGet, path, "", nil, status.Forbidden, nil)
		cred := map[string]string{"username": "memory_" + workspace.ID()[:10], "password": "synthetic-password"}
		b.call(t, http.MethodPost, "/api/v1/auth/register", "", cred, status.Code("created"), nil)
		b.session(t, http.MethodPost, "login", "account", cred)
		return cred
	}
	cred := register(alice)
	register(bob)
	ask := func(b *m3Browser, message string) (workspace.View, string) {
		t.Helper()
		var view workspace.View
		b.call(t, http.MethodPost, conversationsPath, "", nil, status.OK, &view)
		input := consultation.Input{ConversationID: view.ID, Message: message}
		b.call(t, http.MethodPost, consultationPath, workspace.ID(), input, status.OK, nil)
		b.call(t, http.MethodGet, conversationsPath+"/"+view.ID, "", nil, status.OK, &view)
		select {
		case raw := <-requests:
			return view, raw
		default:
			t.Fatal("model did not run")
			return view, ""
		}
	}
	source, _ := ask(alice, first+"。"+secret)
	check := func(b *m3Browser, want string) {
		t.Helper()
		_, raw := ask(b, "另一个问题")
		if strings.Contains(raw, secret) {
			t.Fatal("case crossed conversations")
		}
		for _, text := range []string{first, second, "分点回答"} {
			if strings.Contains(raw, text) != (want == text) {
				t.Fatalf("wrong profile, want %q, got %s", want, raw)
			}
		}
	}
	type preview struct {
		memoryItem
		Previous *memoryItem
	}
	propose := func(view workspace.View, quote string) preview {
		t.Helper()
		input := memoryItem{ConversationID: view.ID, MessageID: view.Turns[0].MessageID, Scope: "account", Kind: "detail", Text: quote}
		var p preview
		alice.call(t, http.MethodPost, proposals, "", input, status.OK, &p)
		if p.Text != quote || p.Scope != "account" {
			t.Fatal("proposal not bound")
		}
		return p
	}
	confirm := func(b *m3Browser, p preview, code status.Code) memoryItem {
		t.Helper()
		var item memoryItem
		b.call(t, http.MethodPost, path, "", map[string]string{"proposal_id": p.ID}, code, &item)
		return item
	}
	input := memoryItem{ConversationID: source.ID, MessageID: source.Turns[0].MessageID, Scope: "account", Kind: "fact", Text: secret}
	alice.call(t, http.MethodPost, proposals, "", input, status.BadRequest, nil)
	input.Kind = "detail"
	input.Text = "虚构的偏好"
	alice.call(t, http.MethodPost, proposals, "", input, status.BadRequest, nil)
	bob.call(t, http.MethodPost, proposals, "", input, status.NotFound, nil)
	input.Scope = "conversation"
	input.Text = secret
	var local preview
	alice.call(t, http.MethodPost, proposals, "", input, status.OK, &local)
	confirm(alice, local, status.OK)
	p := propose(source, first)
	stale := propose(source, first)
	check(alice, "")
	confirm(bob, p, status.NotFound)
	saved := confirm(alice, p, status.OK)
	if saved.ID == "" || confirm(alice, p, status.OK).ID != saved.ID {
		t.Fatal("confirmation not idempotent")
	}
	confirm(alice, stale, status.IdempotencyConflict)
	alice.session(t, http.MethodPost, "logout", "visitor", nil)
	alice.session(t, http.MethodPost, "login", "account", cred)
	check(alice, first)
	check(bob, "")
	var page struct{ Items []memoryItem }
	alice.call(t, http.MethodGet, path+"?conversation_id="+source.ID, "", nil, status.OK, &page)
	if len(page.Items) != 1 || page.Items[0].Text != secret {
		t.Fatal("wrong scope")
	}
	newer, _ := ask(alice, second)
	replace := propose(newer, second)
	if replace.Previous == nil || replace.Previous.Text != first {
		t.Fatal("missing preview of replaced preference")
	}
	edit := memoryItem{Revision: saved.Revision, Text: "分点回答"}
	bob.call(t, http.MethodPatch, path+"/"+saved.ID, "", edit, status.NotFound, nil)
	alice.call(t, http.MethodPatch, path+"/"+saved.ID, "", edit, status.OK, nil)
	confirm(alice, replace, status.IdempotencyConflict)
	check(alice, "分点回答")
	// Both tabs preview the same revision. Only one may retire it.
	left, right := propose(newer, second), propose(newer, second)
	tryConfirm := func(p preview) error {
		return alice.request(http.MethodPost, path, "", map[string]string{"proposal_id": p.ID}, status.OK, nil)
	}
	done := make(chan error, 1)
	go func() { done <- tryConfirm(left) }()
	errRight := tryConfirm(right)
	errLeft := <-done
	if (errLeft == nil) == (errRight == nil) {
		t.Fatalf("expected one winner: %v / %v", errLeft, errRight)
	}
	conflict := errRight
	if errLeft != nil {
		conflict = errLeft
	}
	if !strings.Contains(conflict.Error(), `409 returned "idempotency_conflict"`) {
		t.Fatal(conflict)
	}
	alice.call(t, http.MethodGet, path+"?scope=account", "", nil, status.OK, &page)
	if len(page.Items) != 1 || page.Items[0].Text != second {
		t.Fatal("more than one active preference")
	}
	fresh := page.Items[0]
	check(alice, second)
	alice.call(t, http.MethodDelete, path+"/"+fresh.ID, "", fresh, status.OK, nil)
	check(alice, "")
	confirm(alice, propose(newer, second), status.OK)
	orphan := propose(source, first)
	alice.call(t, http.MethodDelete, conversationsPath+"/"+source.ID, "", nil, status.OK, nil)
	confirm(alice, orphan, status.NotFound)
	check(alice, second)
	alice.call(t, http.MethodDelete, conversationsPath+"/"+newer.ID, "", nil, status.OK, nil)
	check(alice, "")
}
