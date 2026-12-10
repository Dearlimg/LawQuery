package workspace

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
	"github.com/redis/go-redis/v9"
)

const (
	guestMaxRuns      = 24
	guestWriteRetries = 6
)

type guestRequest struct {
	Run     Run
	Message string
	Outcome *Outcome
}

type guestState struct {
	View    View
	Deleted bool
	Active  string
	Runs    map[string]guestRequest
	Stops   map[string]time.Time
}

type Guest struct {
	cache *Cache
}

func NewGuest(cache *Cache) *Guest {
	return &Guest{cache: cache}
}

func (g *Guest) key(subject string) string {
	return cachePrefix + "anon:" + subject
}

func (g *Guest) modify(
	ctx context.Context, subject string, expires time.Time, create bool, change func(*guestState) error,
) error {
	key := g.key(subject)
	for range guestWriteRetries {
		err := g.cache.redis.Watch(ctx, func(tx *redis.Tx) error {
			var state guestState
			raw, err := tx.Get(ctx, key).Bytes()
			switch {
			case err == nil:
				if err = json.Unmarshal(raw, &state); err != nil {
					return err
				}
			case errors.Is(err, redis.Nil) && create:
				state = guestState{View: EmptyView(ID()), Runs: make(map[string]guestRequest)}
			case errors.Is(err, redis.Nil):
				return ErrMissing
			default:
				return err
			}
			if state.Deleted || !time.Now().Before(expires) {
				return ErrMissing
			}
			if err = change(&state); err != nil {
				return err
			}
			raw, err = json.Marshal(state)
			if err != nil {
				return err
			}
			_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
				pipe.SetArgs(ctx, key, raw, redis.SetArgs{ExpireAt: expires})
				return nil
			})
			return err
		}, key)
		if !errors.Is(err, redis.TxFailedErr) {
			return err
		}
	}
	return ErrBusy
}

func (g *Guest) Current(ctx context.Context, subject string, expires time.Time) (View, error) {
	var view View
	err := g.modify(ctx, subject, expires, true, func(state *guestState) error {
		recoverGuestRun(state)
		view = state.View
		return nil
	})
	return view, err
}

func (g *Guest) Delete(ctx context.Context, subject string, expires time.Time) error {
	return g.modify(ctx, subject, expires, true, func(state *guestState) error {
		*state = guestState{Deleted: true}
		return nil
	})
}

func recoverGuestRun(state *guestState) {
	if state.Active == "" {
		return
	}
	entry := state.Runs[state.Active]
	if !time.Now().Before(entry.Run.Deadline) {
		saveGuestOutcome(state, state.Active, entry, terminal(entry.Run, status.Timeout))
	}
}

func saveGuestOutcome(state *guestState, key string, entry guestRequest, outcome Outcome) {
	outcome.Result.RunID, outcome.Result.ConversationID = entry.Run.ID, entry.Run.ConversationID
	entry.Outcome = &outcome
	state.Runs[key] = entry
	state.Active = ""
	turn := consultation.Turn{MessageID: entry.Run.ID, Message: entry.Message, Result: outcome.Result}
	state.View.Turns = append(state.View.Turns, turn)
	if len(state.View.Turns) > VisibleTurns {
		state.View.Turns = state.View.Turns[len(state.View.Turns)-VisibleTurns:]
	}
	state.View.Facts = appendFact(state.View.Facts, turn)
}

func (g *Guest) Begin(
	ctx context.Context, subject string, expires time.Time, key [32]byte, run Run, message string,
) (Admission, error) {
	keyText := hex.EncodeToString(key[:])
	requested := run.ConversationID
	var admission Admission
	var decision error
	err := g.modify(ctx, subject, expires, true, func(state *guestState) error {
		admission = Admission{}
		decision = nil
		if requested != "" && requested != state.View.ID {
			return ErrMissing
		}
		recoverGuestRun(state)
		if entry, ok := state.Runs[keyText]; ok {
			switch {
			case entry.Run.Digest != run.Digest:
				decision = ErrConflict
			case entry.Outcome == nil:
				decision = ErrBusy
			default:
				admission = Admission{Run: entry.Run, Outcome: entry.Outcome}
			}
			return nil
		}
		if state.Active != "" {
			decision = ErrBusy
			return nil
		}
		if len(state.Runs) >= guestMaxRuns {
			decision = ErrLimited
			return nil
		}
		run.ConversationID = state.View.ID
		admission = Admission{Run: run, View: state.View}
		entry := guestRequest{Run: run, Message: message}
		state.Runs[keyText], state.Active = entry, keyText
		if time.Now().Before(state.Stops[keyText]) {
			saveGuestOutcome(state, keyText, entry, terminal(run, status.UserCancelled))
			admission.Outcome = state.Runs[keyText].Outcome
			delete(state.Stops, keyText)
		}
		return nil
	})
	if err != nil {
		return Admission{}, err
	}
	return admission, decision
}

func (g *Guest) Finish(
	ctx context.Context, subject string, expires time.Time, key [32]byte, id string, outcome Outcome,
) (Outcome, error) {
	keyText := hex.EncodeToString(key[:])
	var saved Outcome
	err := g.modify(ctx, subject, expires, false, func(state *guestState) error {
		recoverGuestRun(state)
		entry, ok := state.Runs[keyText]
		if !ok || entry.Run.ID != id {
			return ErrMissing
		}
		if entry.Outcome == nil {
			saveGuestOutcome(state, keyText, entry, outcome)
			entry = state.Runs[keyText]
		}
		saved = *entry.Outcome
		return nil
	})
	return saved, err
}

func (g *Guest) Cancel(ctx context.Context, subject string, expires time.Time, key [32]byte) (*Outcome, error) {
	keyText := hex.EncodeToString(key[:])
	var saved *Outcome
	err := g.modify(ctx, subject, expires, true, func(state *guestState) error {
		recoverGuestRun(state)
		saved = nil
		entry, ok := state.Runs[keyText]
		if !ok {
			now := time.Now()
			if state.Stops == nil {
				state.Stops = make(map[string]time.Time)
			}
			for pending, until := range state.Stops {
				if !now.Before(until) {
					delete(state.Stops, pending)
				}
			}
			if len(state.Stops) >= guestMaxRuns {
				return ErrLimited
			}
			state.Stops[keyText] = now.Add(preCancelTTL)
			return nil
		}
		if entry.Outcome == nil {
			saveGuestOutcome(state, keyText, entry, terminal(entry.Run, status.UserCancelled))
			entry = state.Runs[keyText]
		}
		saved = entry.Outcome
		return nil
	})
	return saved, err
}

func (g *Guest) Running(ctx context.Context, subject string, key [32]byte, id string) (bool, error) {
	raw, err := g.cache.redis.Get(ctx, g.key(subject)).Bytes()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var state guestState
	if err = json.Unmarshal(raw, &state); err != nil {
		return false, err
	}
	entry := state.Runs[hex.EncodeToString(key[:])]
	return !state.Deleted && entry.Run.ID == id && entry.Outcome == nil, nil
}
