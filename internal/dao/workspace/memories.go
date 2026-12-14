package workspace

import (
	"context"
	"database/sql"
	"errors"

	"LawQuery/internal/logic/consultation"
)

type MemoryItem struct {
	Kind           string `json:"kind"`
	Scope          string `json:"scope"`
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
	Text           string `json:"text"`
	Revision       int64  `json:"revision"`
}

type MemoryProposal struct {
	MemoryItem
	PreviousID       string `json:"previous_id,omitempty"`
	PreviousRevision int64  `json:"previous_revision,omitempty"`
}

const memoryFields = "id, source_conversation_id, source_message_id, JSON_UNQUOTE(value_json), revision, scope, memory_type"

func (m *MemoryItem) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&m.ID, &m.ConversationID, &m.MessageID, &m.Text, &m.Revision, &m.Scope, &m.Kind)
}

func CurrentPreference(ctx context.Context, db databaseReader, user int64, kind string) (*MemoryItem, error) {
	var item MemoryItem
	err := item.scan(db.QueryRowContext(ctx, `SELECT `+memoryFields+` FROM memory_items
 WHERE user_id=? AND scope='account' AND memory_type=? AND deleted_at IS NULL`, user, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &item, err
}

func ConfirmedMemory(ctx context.Context, db databaseReader, user int64, id []byte) (MemoryItem, error) {
	var item MemoryItem
	err := item.scan(db.QueryRowContext(ctx, `SELECT `+memoryFields+` FROM memory_items
 WHERE user_id=? AND proposal_id=? AND deleted_at IS NULL`, user, id))
	return item, err
}

// Serialize confirmations with source deletion. Retiring the old entry and inserting
// the new one together keeps stale preferences from returning on deletion.
func ConfirmMemory(ctx context.Context, db *sql.DB, user int64, id []byte, p MemoryProposal) (MemoryItem, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return MemoryItem{}, err
	}
	defer tx.Rollback()
	if err := lockUser(ctx, tx, user); err != nil {
		return MemoryItem{}, err
	}
	item, err := ConfirmedMemory(ctx, tx, user, id)
	if !errors.Is(err, sql.ErrNoRows) {
		return item, err
	}
	if p.Scope == consultation.AccountMemory {
		if err := retirePreference(ctx, tx, user, p); err != nil {
			return MemoryItem{}, err
		}
	}
	result, err := tx.ExecContext(ctx, `
INSERT INTO memory_items
(proposal_id,user_id,source_conversation_id,source_message_id,scope,memory_type,value_json)
SELECT ?,user_id,conversation_id,id,?,?,JSON_QUOTE(?)
FROM messages WHERE user_id=? AND conversation_id=? AND id=? AND role='user'
 AND LOCATE(CAST(? AS BINARY), CAST(JSON_UNQUOTE(JSON_EXTRACT(content,'$.text')) AS BINARY))>0
ON DUPLICATE KEY UPDATE revision=memory_items.revision`,
		id, p.Scope, p.Kind, p.Text,
		user, p.ConversationID, p.MessageID, p.Text,
	)
	if err != nil {
		return MemoryItem{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return MemoryItem{}, err
	}
	if n != 1 {
		return MemoryItem{}, ErrMissing
	}
	item, err = ConfirmedMemory(ctx, tx, user, id)
	if err != nil {
		return MemoryItem{}, err
	}
	return item, tx.Commit()
}

func retirePreference(ctx context.Context, tx *sql.Tx, user int64, p MemoryProposal) error {
	current, err := CurrentPreference(ctx, tx, user, p.Kind)
	if err != nil {
		return err
	}
	if current == nil && p.PreviousID == "" {
		return nil
	}
	if current == nil || current.ID != p.PreviousID {
		return ErrConflict
	}
	result, err := tx.ExecContext(ctx, `UPDATE memory_items SET deleted_at=UTC_TIMESTAMP(6),value_json=JSON_QUOTE('')
 WHERE user_id=? AND id=? AND revision=? AND deleted_at IS NULL`,
		user, p.PreviousID, p.PreviousRevision,
	)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrConflict
	}
	return err
}

type MemoryFilter struct {
	Scope, Conversation string
	Limit               int
}

func Memories(ctx context.Context, db *sql.DB, user int64, filter MemoryFilter) ([]MemoryItem, error) {
	query := "SELECT " + memoryFields + " FROM memory_items WHERE user_id=? AND deleted_at IS NULL"
	args := []any{user}
	if filter.Scope != "" {
		query += " AND scope=?"
		args = append(args, filter.Scope)
	}
	if filter.Conversation != "" {
		query += " AND source_conversation_id=?"
		args = append(args, filter.Conversation)
	}
	rows, err := db.QueryContext(ctx, query+" ORDER BY updated_at DESC,id DESC LIMIT ?", append(args, filter.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]MemoryItem, 0)
	for rows.Next() {
		var item MemoryItem
		if err := item.scan(rows); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
