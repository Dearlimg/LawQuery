package workspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"

	"LawQuery/internal/logic/consultation"
)

const conversationPage = 30

type Account struct {
	db    *sql.DB
	cache *Cache
}

func NewAccount(db *sql.DB, cache *Cache) *Account {
	return &Account{db: db, cache: cache}
}

func accountSubject(user int64) string {
	return "account:" + strconv.FormatInt(user, 10)
}

func (a *Account) UserSubject(user int64) string {
	return a.cache.Subject(accountSubject(user))
}

type databaseReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (a *Account) Current(ctx context.Context, user int64) (View, error) {
	var id string
	err := a.db.QueryRowContext(ctx, `
SELECT id FROM conversations WHERE user_id = ? ORDER BY updated_at DESC, id DESC LIMIT 1`, user).Scan(&id)
	if err == sql.ErrNoRows {
		return EmptyView(""), nil
	}
	if err != nil {
		return View{}, err
	}
	return a.View(ctx, user, id)
}

func (a *Account) View(ctx context.Context, user int64, id string) (View, error) {
	return accountView(ctx, a.db, user, id)
}

func accountView(ctx context.Context, db databaseReader, user int64, id string) (View, error) {
	view := EmptyView(id)
	var summary []byte
	err := db.QueryRowContext(ctx, `
SELECT summary FROM conversations WHERE user_id = ? AND id = ?`, user, id).Scan(&summary)
	if err != nil {
		return View{}, storeError(err)
	}
	if len(summary) > 0 {
		if err := json.Unmarshal(summary, &view.Facts); err != nil {
			return View{}, err
		}
	}
	rows, err := db.QueryContext(ctx, `
SELECT u.id, u.content, r.response_payload
FROM consultation_runs r
JOIN messages u ON u.user_id = r.user_id AND u.conversation_id = r.conversation_id
    AND u.run_id = r.id AND u.role = 'user'
WHERE r.user_id = ? AND r.conversation_id = ? AND r.status <> 'running'
ORDER BY u.id DESC LIMIT ?`, user, id, VisibleTurns)
	if err != nil {
		return View{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var turn consultation.Turn
		var content, response []byte
		if err := rows.Scan(&turn.MessageID, &content, &response); err != nil {
			return View{}, err
		}
		var payload messageContent
		var outcome Outcome
		if err := json.Unmarshal(content, &payload); err != nil {
			return View{}, err
		}
		if err := json.Unmarshal(response, &outcome); err != nil {
			return View{}, err
		}
		turn.Message, turn.Result = payload.Text, outcome.Result
		view.Turns = append(view.Turns, turn)
	}
	if err := rows.Err(); err != nil {
		return View{}, err
	}
	for left, right := 0, len(view.Turns)-1; left < right; left, right = left+1, right-1 {
		view.Turns[left], view.Turns[right] = view.Turns[right], view.Turns[left]
	}
	return view, nil
}

func (a *Account) List(ctx context.Context, user int64, before string) (List, error) {
	query := `SELECT c.id, c.title FROM conversations c WHERE c.user_id = ?`
	args := []any{user}
	if before != "" {
		query += ` AND (c.updated_at, c.id) < (SELECT anchor.updated_at, anchor.id
                  FROM conversations anchor WHERE anchor.user_id = ? AND anchor.id = ?)`
		args = append(args, user, before)
	}
	query += ` ORDER BY c.updated_at DESC, c.id DESC LIMIT ?`
	args = append(args, conversationPage+1)
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return List{}, err
	}
	defer rows.Close()
	page := List{Items: []ListItem{}}
	for rows.Next() {
		var item ListItem
		if err := rows.Scan(&item.ID, &item.Title); err != nil {
			return List{}, err
		}
		page.Items = append(page.Items, item)
	}
	if len(page.Items) > conversationPage {
		page.Items = page.Items[:conversationPage]
		page.NextBefore = page.Items[conversationPage-1].ID
	}
	return page, rows.Err()
}

func (a *Account) Create(ctx context.Context, user int64) (View, error) {
	id, err := insertConversation(ctx, a.db, user)
	return EmptyView(id), err
}

type executor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertConversation(ctx context.Context, db executor, user int64) (string, error) {
	result, err := db.ExecContext(ctx, `INSERT INTO conversations (user_id) VALUES (?)`, user)
	if err != nil {
		return "", err
	}
	id, err := result.LastInsertId()
	return strconv.FormatInt(id, 10), err
}

func lockUser(ctx context.Context, tx *sql.Tx, user int64) error {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id = ? FOR UPDATE`, user).Scan(&id)
	return storeError(err)
}

func (a *Account) Delete(ctx context.Context, user int64, id string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockUser(ctx, tx, user); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO consultation_request_tombstones (user_id, idempotency_key_sha256, expires_at)
SELECT user_id, idempotency_key_sha256, TIMESTAMPADD(SECOND, ?, UTC_TIMESTAMP(6))
FROM consultation_runs WHERE user_id = ? AND conversation_id = ?
ON DUPLICATE KEY UPDATE expires_at = TIMESTAMPADD(SECOND, ?, UTC_TIMESTAMP(6))`,
		int(terminalKeyTTL.Seconds()), user, id, int(terminalKeyTTL.Seconds()),
	)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM conversations WHERE user_id = ? AND id = ?`, user, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrMissing
	}
	return tx.Commit()
}
