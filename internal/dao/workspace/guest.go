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
	View        View
	Other       []View
	RemovedRuns int
	Deleted     bool
	Active      string
	Runs        map[string]guestRequest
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
	state.View.Facts = consultation.AppendReport(state.View.Facts, turn)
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
		recoverGuestRun(state)
		if requested != "" && requested != state.View.ID {
			if state.Active != "" {
				return ErrBusy
			}
			if !state.selectView(requested) {
				return ErrMissing
			}
		}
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
		if len(state.Runs)+state.RemovedRuns >= guestMaxRuns {
			decision = ErrLimited
			return nil
		}
		run.ConversationID = state.View.ID
		admission = Admission{Run: run, View: state.View}
		entry := guestRequest{Run: run, Message: message}
		state.Runs[keyText], state.Active = entry, keyText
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
	err := g.modify(ctx, subject, expires, false, func(state *guestState) error {
		recoverGuestRun(state)
		saved = nil
		entry, ok := state.Runs[keyText]
		if !ok {
			return ErrMissing
		}
		if entry.Outcome == nil {
			saveGuestOutcome(state, keyText, entry, terminal(entry.Run, status.UserCancelled))
			return nil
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
	return guestRunning(raw, key, id)
}

// 停止轮询只关心运行标识和终态是否存在，跳过历史对话和答复正文。
func guestRunning(raw []byte, key [32]byte, id string) (bool, error) {
	var state struct {
		Deleted bool
		Runs    map[string]struct {
			Run     struct{ ID string }
			Outcome *struct{}
		}
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return false, err
	}
	entry := state.Runs[hex.EncodeToString(key[:])]
	return !state.Deleted && entry.Run.ID == id && entry.Outcome == nil, nil
}

func (s *guestState) selectView(id string) bool {
	for i, v := range s.Other {
		if v.ID == id {
			s.Other[i], s.View = s.View, v
			return true
		}
	}
	return false
}

func (g *Guest) Views(ctx context.Context, subject string, expires time.Time, id string) (View, []ListItem, error) {
	var view View
	var items []ListItem
	err := g.modify(ctx, subject, expires, false, func(s *guestState) error {
		recoverGuestRun(s)
		items = nil
		view = View{}
		for _, v := range append([]View{s.View}, s.Other...) {
			if v.ID == id {
				view = v
			}
			title := "新咨询"
			if len(v.Turns) > 0 {
				title = trimRunes(v.Turns[0].Message, maxTitleRunes)
			}
			items = append(items, ListItem{v.ID, title})
		}
		if id != "" && view.ID == "" {
			return ErrMissing
		}
		return nil
	})
	return view, items, err
}

func (s *guestState) changeConversation(remove string) error {
	recoverGuestRun(s)
	if s.Active != "" {
		return ErrBusy
	}
	if remove == "" {
		if len(s.View.Turns) == 0 {
			return nil
		}
		for _, v := range s.Other {
			if len(v.Turns) == 0 {
				s.selectView(v.ID)
				return nil
			}
		}
		s.Other = append([]View{s.View}, s.Other...)
		s.View = EmptyView(ID())
		return nil
	}
	if remove != s.View.ID && !s.selectView(remove) {
		return ErrMissing
	}
	for k, r := range s.Runs {
		if r.Run.ConversationID == remove {
			delete(s.Runs, k)
			s.RemovedRuns++
		}
	}
	if len(s.Other) == 0 {
		s.View = EmptyView(ID())
	} else {
		s.View, s.Other = s.Other[0], s.Other[1:]
	}
	return nil
}

func (g *Guest) ChangeConversation(ctx context.Context, subject string, expires time.Time, remove string) (View, error) {
	var view View
	err := g.modify(ctx, subject, expires, false, func(s *guestState) error {
		if err := s.changeConversation(remove); err != nil {
			return err
		}
		view = s.View
		return nil
	})
	return view, err
}
