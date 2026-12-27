package workspace

import (
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"LawQuery/internal/logic/consultation"
)

func TestGuestRunning(t *testing.T) {
	var key [32]byte
	k := hex.EncodeToString(key[:])
	for _, tc := range []struct {
		deleted, finished bool
		id                string
		want              bool
	}{
		{false, false, "current", true}, {true, false, "current", false}, {false, true, "current", false}, {false, false, "other", false},
	} {
		req := guestRequest{Run: Run{ID: "current"}}
		if tc.finished {
			req.Outcome = &Outcome{}
		}
		raw, err := json.Marshal(guestState{Deleted: tc.deleted, Runs: map[string]guestRequest{k: req}})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := guestRunning(raw, key, tc.id); got != tc.want || err != nil {
			t.Fatal(tc, got, err)
		}
	}
	if _, err := guestRunning([]byte("{"), key, "current"); err == nil {
		t.Fatal("ignored invalid JSON")
	}
}

func BenchmarkGuestPoll(b *testing.B) {
	var key [32]byte
	state := guestState{Runs: map[string]guestRequest{hex.EncodeToString(key[:]): {Run: Run{ID: "current"}}}}
	for i := 0; i < guestMaxRuns-1; i++ {
		result := consultation.Result{Issues: []consultation.Issue{{Text: strings.Repeat("abc", 1000)}}}
		state.View.Turns = append(state.View.Turns, consultation.Turn{Result: result})
		state.Runs[strconv.Itoa(i)] = guestRequest{Outcome: &Outcome{Result: result}}
	}
	raw, err := json.Marshal(state)
	if err != nil {
		b.Fatal(err)
	}
	b.Logf("%d bytes", len(raw))
	b.Run("full", func(b *testing.B) {
		for b.Loop() {
			var s guestState
			if err := json.Unmarshal(raw, &s); err != nil {
				b.Fatal(err)
			}
			e := s.Runs[hex.EncodeToString(key[:])]
			if s.Deleted || e.Run.ID != "current" || e.Outcome != nil {
				b.Fatal("inactive")
			}
		}
	})
	b.Run("status", func(b *testing.B) {
		for b.Loop() {
			if ok, err := guestRunning(raw, key, "current"); !ok || err != nil {
				b.Fatal(err)
			}
		}
	})
}
