// Package workspace stores consultation state and account conversation history.
package workspace

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
	"unicode/utf8"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
)

const (
	VisibleTurns   = 12
	maxFacts       = 12
	maxFactRunes   = 220
	maxTitleRunes  = 60
	terminalKeyTTL = 24 * time.Hour
	preCancelTTL   = time.Minute
	recoveryGrace  = 5 * time.Second
)

var (
	ErrMissing  = errors.New("workspace resource missing")
	ErrConflict = errors.New("request input differs")
	ErrBusy     = errors.New("consultation running")
	ErrLimited  = errors.New("workspace rate limit")
)

type View struct {
	ID    string              `json:"id"`
	Turns []consultation.Turn `json:"turns"`
	Facts []consultation.Fact `json:"facts,omitempty"`
}

func EmptyView(id string) View {
	return View{ID: id, Turns: []consultation.Turn{}}
}

type Outcome struct {
	Code   status.Code         `json:"code"`
	Result consultation.Result `json:"result"`
}

type Run struct {
	ID, ConversationID string
	Route              consultation.Route
	Digest             [sha256.Size]byte
	Revision           int64
	Deadline           time.Time
	SnapshotID         *string
}

type Admission struct {
	Run     Run
	View    View
	Outcome *Outcome
}

type ListItem struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type List struct {
	Items      []ListItem `json:"items"`
	NextBefore string     `json:"next_before,omitempty"`
}

func ID() string {
	var value [16]byte
	rand.Read(value[:])
	return hex.EncodeToString(value[:])
}

func Digest(secret []byte, values ...string) [sha256.Size]byte {
	mac := hmac.New(sha256.New, secret)
	for _, value := range values {
		mac.Write([]byte{0})
		mac.Write([]byte(value))
	}
	var digest [sha256.Size]byte
	mac.Sum(digest[:0])
	return digest
}

func runBytes(id string) []byte {
	value, _ := hex.DecodeString(id)
	return value
}

func terminal(run Run, reason status.Code) Outcome {
	result := consultation.Result{
		RunID: run.ID, ConversationID: run.ConversationID, Route: run.Route,
		Status: status.ServiceUnavailable, StopReason: reason, SnapshotID: run.SnapshotID,
		Citations: []corpus.Citation{},
		Issues: []consultation.Issue{{
			Status: status.ServiceUnavailable, Text: "本轮处理已中断，请重试。",
			CitationIDs: []string{},
		}},
	}
	if reason == status.UserCancelled {
		return Outcome{Code: status.OK, Result: result.AsCancelled()}
	}
	return Outcome{Code: status.ConsultationTimeout, Result: result}
}

func trimRunes(text string, size int) string {
	if utf8.RuneCountInString(text) <= size {
		return text
	}
	return string([]rune(text)[:size-1]) + "…"
}

func appendFact(facts []consultation.Fact, turn consultation.Turn) []consultation.Fact {
	if turn.Result.Route != consultation.RouteAgent || turn.MessageID == "" {
		return facts
	}
	facts = append(facts, consultation.Fact{MessageID: turn.MessageID, Text: trimRunes(turn.Message, maxFactRunes)})
	if len(facts) > maxFacts {
		facts = facts[len(facts)-maxFacts:]
	}
	return facts
}

func storeError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrMissing
	}
	return err
}
