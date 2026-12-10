package workspace

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
)

type messageContent struct {
	Text string `json:"text"`
}

type storedRun struct {
	Run
	outcome *Outcome
	expired bool
}

const runSelect = `
SELECT LOWER(HEX(id)), conversation_id, conversation_revision, route, corpus_release_id, request_sha256,
    deadline_at, deadline_at <= UTC_TIMESTAMP(6), response_payload
FROM consultation_runs
`

func scanRun(row *sql.Row) (storedRun, error) {
	var entry storedRun
	var digest, payload []byte
	err := row.Scan(
		&entry.ID, &entry.ConversationID, &entry.Revision, &entry.Route,
		&entry.SnapshotID, &digest, &entry.Deadline, &entry.expired, &payload,
	)
	if err != nil {
		return storedRun{}, storeError(err)
	}
	copy(entry.Digest[:], digest)
	if len(payload) > 0 {
		entry.outcome = new(Outcome)
		if err := json.Unmarshal(payload, entry.outcome); err != nil {
			return storedRun{}, err
		}
	}
	return entry, nil
}

func runForKey(ctx context.Context, tx *sql.Tx, user int64, key [32]byte) (storedRun, error) {
	const query = runSelect + `WHERE user_id = ? AND idempotency_key_sha256 = ? FOR UPDATE`
	return scanRun(tx.QueryRowContext(ctx, query, user, key[:]))
}

func (a *Account) Begin(
	ctx context.Context, user int64, key [32]byte, run Run, message string,
) (Admission, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return Admission{}, err
	}
	defer tx.Rollback()
	if err = lockUser(ctx, tx, user); err != nil {
		return Admission{}, err
	}
	entry, err := runForKey(ctx, tx, user, key)
	if err == nil {
		if entry.Digest != run.Digest {
			return Admission{}, ErrConflict
		}
		if entry.outcome == nil {
			if !entry.expired {
				return Admission{}, ErrBusy
			}
			outcome := terminal(entry.Run, status.Timeout)
			if err = closeRun(ctx, tx, user, entry.Run, outcome, http.StatusGatewayTimeout); err != nil {
				return Admission{}, err
			}
			entry.outcome = &outcome
		}
		return Admission{Run: entry.Run, Outcome: entry.outcome}, tx.Commit()
	}
	if !errors.Is(err, ErrMissing) {
		return Admission{}, err
	}
	if _, err = tx.ExecContext(ctx, `
DELETE FROM consultation_request_tombstones WHERE user_id = ? AND expires_at <= UTC_TIMESTAMP(6)`, user); err != nil {
		return Admission{}, err
	}
	deleted, err := isDeleted(ctx, tx, user, key)
	if err != nil {
		return Admission{}, err
	}
	if deleted {
		return Admission{}, ErrMissing
	}

	if run.ConversationID == "" {
		run.ConversationID, err = insertConversation(ctx, tx, user)
		if err != nil {
			return Admission{}, err
		}
	}
	var revision int64
	err = tx.QueryRowContext(ctx, `
SELECT revision FROM conversations WHERE user_id = ? AND id = ? FOR UPDATE`, user, run.ConversationID).Scan(&revision)
	if err != nil {
		return Admission{}, storeError(err)
	}
	const activeQuery = runSelect + `WHERE user_id = ? AND conversation_id = ? AND status = 'running'
ORDER BY deadline_at LIMIT 1 FOR UPDATE`
	active, err := scanRun(tx.QueryRowContext(ctx, activeQuery, user, run.ConversationID))
	switch {
	case err == nil && !active.expired:
		return Admission{}, ErrBusy
	case err == nil:
		outcome := terminal(active.Run, status.Timeout)
		if err = closeRun(ctx, tx, user, active.Run, outcome, http.StatusGatewayTimeout); err != nil {
			return Admission{}, err
		}
		revision++
	case !errors.Is(err, ErrMissing):
		return Admission{}, err
	}
	run.Revision = revision
	view, err := accountView(ctx, tx, user, run.ConversationID)
	if err != nil {
		return Admission{}, err
	}
	subject := a.UserSubject(user)
	preCancelled, err := a.cache.wasCancelled(ctx, subject, key)
	if err != nil {
		return Admission{}, err
	}
	var keepLease bool
	if !preCancelled {
		if err = a.cache.acquire(ctx, subject, run); err != nil {
			return Admission{}, err
		}
		defer func() {
			if !keepLease {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
				defer cancel()
				_ = a.cache.Release(cleanup, subject, run)
			}
		}()
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO consultation_runs (
    id, user_id, conversation_id, conversation_revision, idempotency_key_sha256, request_sha256,
    corpus_release_id, route, deadline_at, policy_versions
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, TIMESTAMPADD(MICROSECOND, ?, UTC_TIMESTAMP(6)), JSON_OBJECT('consultation', 'm3-v1'))`,
		runBytes(run.ID), user, run.ConversationID, run.Revision, key[:], run.Digest[:],
		run.SnapshotID, run.Route, time.Until(run.Deadline).Microseconds(),
	)
	if err != nil {
		return Admission{}, err
	}
	payload, _ := json.Marshal(messageContent{Text: message})
	if _, err = tx.ExecContext(ctx, `
INSERT INTO messages (user_id, conversation_id, run_id, role, content) VALUES (?, ?, ?, 'user', ?)`,
		user, run.ConversationID, runBytes(run.ID), payload,
	); err != nil {
		return Admission{}, err
	}
	admission := Admission{Run: run, View: view}
	if preCancelled {
		outcome := terminal(run, status.UserCancelled)
		if err = closeRun(ctx, tx, user, run, outcome, http.StatusOK); err != nil {
			return Admission{}, err
		}
		admission.Outcome = &outcome
	}
	if err = tx.Commit(); err != nil {
		return Admission{}, err
	}
	keepLease = !preCancelled
	return admission, nil
}

func isDeleted(ctx context.Context, tx *sql.Tx, user int64, key [32]byte) (bool, error) {
	var deleted int
	err := tx.QueryRowContext(ctx, `
SELECT 1 FROM consultation_request_tombstones
WHERE user_id = ? AND idempotency_key_sha256 = ? AND expires_at > UTC_TIMESTAMP(6)`, user, key[:]).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (a *Account) Finish(
	ctx context.Context, user int64, key [32]byte, id string, outcome Outcome, httpCode int,
) (Outcome, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return Outcome{}, err
	}
	defer tx.Rollback()
	if err = lockUser(ctx, tx, user); err != nil {
		return Outcome{}, err
	}
	entry, err := runForKey(ctx, tx, user, key)
	if err != nil {
		return Outcome{}, err
	}
	if entry.ID != id {
		return Outcome{}, ErrMissing
	}
	if entry.outcome != nil {
		return *entry.outcome, tx.Commit()
	}
	if entry.expired {
		outcome, httpCode = terminal(entry.Run, status.Timeout), http.StatusGatewayTimeout
	}
	if err = closeRun(ctx, tx, user, entry.Run, outcome, httpCode); err != nil {
		return Outcome{}, err
	}
	return outcome, tx.Commit()
}

func (a *Account) Cancel(ctx context.Context, user int64, key [32]byte) (*Outcome, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = lockUser(ctx, tx, user); err != nil {
		return nil, err
	}
	entry, err := runForKey(ctx, tx, user, key)
	if errors.Is(err, ErrMissing) {
		deleted, err := isDeleted(ctx, tx, user, key)
		if err != nil {
			return nil, err
		}
		if deleted {
			return nil, ErrMissing
		}
		return nil, a.cache.preCancel(ctx, a.UserSubject(user), key)
	}
	if err != nil {
		return nil, err
	}
	if entry.outcome != nil {
		return entry.outcome, tx.Commit()
	}
	code := http.StatusOK
	outcome := terminal(entry.Run, status.UserCancelled)
	if entry.expired {
		outcome, code = terminal(entry.Run, status.Timeout), http.StatusGatewayTimeout
	}
	if err = closeRun(ctx, tx, user, entry.Run, outcome, code); err != nil {
		return nil, err
	}
	return nil, tx.Commit()
}

func closeRun(ctx context.Context, tx *sql.Tx, user int64, run Run, outcome Outcome, httpCode int) error {
	var messageID string
	var userContent, summary []byte
	err := tx.QueryRowContext(ctx, `
SELECT m.id, m.content, c.summary
FROM messages m JOIN conversations c ON c.user_id = m.user_id AND c.id = m.conversation_id
WHERE m.user_id = ? AND m.conversation_id = ? AND c.revision = ? AND m.run_id = ? AND m.role = 'user'
FOR UPDATE`, user, run.ConversationID, run.Revision, runBytes(run.ID)).Scan(&messageID, &userContent, &summary)
	if err != nil {
		return storeError(err)
	}
	var message messageContent
	if err = json.Unmarshal(userContent, &message); err != nil {
		return err
	}
	var facts []consultation.Fact
	if len(summary) > 0 {
		if err = json.Unmarshal(summary, &facts); err != nil {
			return err
		}
	}
	facts = appendFact(facts, consultation.Turn{MessageID: messageID, Message: message.Text, Result: outcome.Result})
	newSummary, _ := json.Marshal(facts)
	payload, err := json.Marshal(outcome)
	if err != nil {
		return err
	}
	state := "completed"
	switch {
	case outcome.Result.Status == status.Cancelled:
		state = "cancelled"
	case outcome.Code != status.OK:
		state = "failed"
	}
	updated, err := tx.ExecContext(ctx, `
UPDATE consultation_runs SET status = ?, finished_at = UTC_TIMESTAMP(6), stop_reason = ?,
    response_status = ?, response_payload = ?
WHERE id = ? AND user_id = ? AND status = 'running'`,
		state, outcome.Result.StopReason, httpCode, payload, runBytes(run.ID), user,
	)
	if err != nil {
		return err
	}
	if n, err := updated.RowsAffected(); err != nil || n != 1 {
		return ErrMissing
	}
	if _, err = tx.ExecContext(ctx, `
INSERT INTO messages (user_id, conversation_id, run_id, role, content) VALUES (?, ?, ?, 'assistant', ?)`,
		user, run.ConversationID, runBytes(run.ID), payload,
	); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
UPDATE conversations SET revision = revision + 1, summary = ?,
    title = IF(title = '', ?, title), updated_at = UTC_TIMESTAMP(6)
WHERE user_id = ? AND id = ? AND revision = ?`,
		newSummary, trimRunes(message.Text, maxTitleRunes), user, run.ConversationID, run.Revision,
	)
	return err
}

func (a *Account) Running(ctx context.Context, user int64, key [32]byte, id string) (bool, error) {
	var storedID []byte
	err := a.db.QueryRowContext(ctx, `
SELECT id FROM consultation_runs
WHERE user_id = ? AND idempotency_key_sha256 = ? AND status = 'running'`, user, key[:]).Scan(&storedID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return bytes.Equal(storedID, runBytes(id)), err
}
