package workspace

import (
	"testing"
	"time"

	"LawQuery/internal/logic/consultation"
)

func TestGuestConversationIsolation(t *testing.T) {
	s := guestState{View: EmptyView("first"), Runs: map[string]guestRequest{}}
	s.View.Turns = append(s.View.Turns, consultation.Turn{Message: "第一事项"})
	s.View.Facts = []consultation.Fact{{Text: "第一事项事实"}}
	s.Runs["a"] = guestRequest{Run: Run{ConversationID: "first"}}
	if err := s.changeConversation(""); err != nil {
		t.Fatal(err)
	}
	second := s.View.ID
	if second == "first" || len(s.View.Facts)+len(s.View.Turns) != 0 {
		t.Fatal("inherited context")
	}
	if err := s.changeConversation(""); err != nil || s.View.ID != second {
		t.Fatal("duplicate empty conversation")
	}
	s.Runs["b"] = guestRequest{Run: Run{ConversationID: second, Deadline: time.Now().Add(time.Hour)}}
	s.Active = "b"
	if err := s.changeConversation("first"); err != ErrBusy {
		t.Fatal("changed state during run")
	}
	saveGuestOutcome(&s, "b", s.Runs["b"], Outcome{})
	if !s.selectView("first") || len(s.View.Turns) != 1 || s.View.Facts[0].Text != "第一事项事实" {
		t.Fatal("lost context")
	}
	if err := s.changeConversation(second); err != nil {
		t.Fatal(err)
	}
	if s.View.ID != "first" || len(s.Other) != 0 || len(s.Runs) != 1 || s.Runs["a"].Run.ConversationID != "first" || s.RemovedRuns != 1 {
		t.Fatal("incorrect deletion or quota")
	}
	if err := s.changeConversation(second); err != ErrMissing {
		t.Fatal("deleted conversation still present")
	}
}
