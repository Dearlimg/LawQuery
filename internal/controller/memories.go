package controller

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"LawQuery/internal/dao/workspace"
	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

type memories struct {
	db    *sql.DB
	redis *redis.Client
	auth  *identities
}

type memoryItem struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
	Text           string `json:"text"`
	Revision       int64  `json:"revision"`
}

func newMemories(db *sql.DB, client *redis.Client, auth *identities) *memories {
	return &memories{db: db, redis: client, auth: auth}
}

func (m *memories) register(router *gin.Engine) {
	router.POST("/api/v1/memory-proposals", checkSameOrigin(), m.handle(m.propose))
	router.GET("/api/v1/memories", m.handle(m.list))
	router.POST("/api/v1/memories", checkSameOrigin(), m.handle(m.confirm))
	router.PATCH("/api/v1/memories/:id", checkSameOrigin(), m.handle(m.change))
	router.DELETE("/api/v1/memories/:id", checkSameOrigin(), m.handle(m.change))
}

func (m *memories) handle(next func(*gin.Context, int64)) gin.HandlerFunc {
	return func(c *gin.Context) {
		who, code := m.auth.resolve(c, false)
		if code != status.OK {
			respond(c, code, nil)
			return
		}
		if who.UserID == 0 || (c.Request.Method != http.MethodGet && !m.auth.canWrite(c, who)) {
			respond(c, status.Forbidden, nil)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		next(c, who.UserID)
	}
}

func proposalKey(subject, id string) string {
	return "lawquery:memory-proposal:" + subject + ":" + id
}

func (m *memories) propose(c *gin.Context, user int64) {
	var item memoryItem
	if c.ShouldBindJSON(&item) != nil || !numericID(item.ConversationID) || !numericID(item.MessageID) {
		respond(c, status.BadRequest, nil)
		return
	}
	ctx := c.Request.Context()
	err := m.db.QueryRowContext(ctx, `
SELECT JSON_UNQUOTE(JSON_EXTRACT(content, '$.text')) FROM messages
WHERE user_id=? AND conversation_id=? AND id=? AND role='user'
`, user, item.ConversationID, item.MessageID).Scan(&item.Text)
	if err != nil {
		memoryReply(c, nil, err)
		return
	}
	item.ID = workspace.ID()
	item.Revision = 0
	raw, err := json.Marshal(item)
	if err == nil {
		err = m.redis.Set(ctx, proposalKey(accountMemorySubject(user), item.ID), raw, 10*time.Minute).Err()
	}
	memoryReply(c, item, err)
}

func accountMemorySubject(user int64) string {
	return strconv.FormatInt(user, 10)
}

const memoryFields = "id, source_conversation_id, source_message_id, JSON_UNQUOTE(value_json), revision"

func (m *memories) confirm(c *gin.Context, user int64) {
	var input struct {
		ID string `json:"proposal_id"`
	}
	if c.ShouldBindJSON(&input) != nil {
		respond(c, status.BadRequest, nil)
		return
	}
	id, err := hex.DecodeString(input.ID)
	if err != nil || len(id) != 16 {
		respond(c, status.BadRequest, nil)
		return
	}
	ctx := c.Request.Context()
	lookup := func() (item memoryItem, err error) {
		err = m.db.QueryRowContext(ctx, "SELECT "+memoryFields+" FROM memory_items WHERE user_id=? AND proposal_id=? AND deleted_at IS NULL",
			user, id).Scan(&item.ID, &item.ConversationID, &item.MessageID, &item.Text, &item.Revision)
		return
	}
	item, err := lookup()
	if !errors.Is(err, sql.ErrNoRows) {
		memoryReply(c, item, err)
		return
	}
	key := proposalKey(accountMemorySubject(user), hex.EncodeToString(id))
	raw, err := m.redis.Get(ctx, key).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			item, err = lookup()
		}
		memoryReply(c, item, err)
		return
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		memoryReply(c, nil, err)
		return
	}
	_, err = m.db.ExecContext(ctx, `
INSERT INTO memory_items
(proposal_id,user_id,source_conversation_id,source_message_id,scope,memory_type,value_json)
SELECT ?,user_id,conversation_id,id,'conversation','fact',JSON_EXTRACT(content, '$.text')
FROM messages WHERE user_id=? AND conversation_id=? AND id=? AND role='user'
ON DUPLICATE KEY UPDATE revision=memory_items.revision
`, id, user, item.ConversationID, item.MessageID)
	if err == nil {
		item, err = lookup()
	}
	memoryReply(c, item, err)
}

func (m *memories) list(c *gin.Context, user int64) {
	conv := c.Query("conversation_id")
	if conv != "" && !numericID(conv) {
		respond(c, status.BadRequest, nil)
		return
	}
	items, err := m.items(c.Request.Context(), user, conv)
	memoryReply(c, gin.H{"items": items}, err)
}

func (m *memories) items(ctx context.Context, user int64, conv string) ([]memoryItem, error) {
	query := "SELECT " + memoryFields + " FROM memory_items WHERE user_id=? AND scope='conversation' AND deleted_at IS NULL"
	args := []any{user}
	if conv != "" {
		query += " AND source_conversation_id=?"
		args = append(args, conv)
	}
	rows, err := m.db.QueryContext(ctx, query+" ORDER BY id DESC LIMIT 100", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]memoryItem, 0)
	for rows.Next() {
		var item memoryItem
		if err := rows.Scan(&item.ID, &item.ConversationID, &item.MessageID, &item.Text, &item.Revision); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (m *memories) change(c *gin.Context, user int64) {
	id := c.Param("id")
	if !numericID(id) {
		respond(c, status.NotFound, nil)
		return
	}
	var input memoryItem
	if c.ShouldBindJSON(&input) != nil || input.Revision < 1 {
		respond(c, status.BadRequest, nil)
		return
	}
	query := "UPDATE memory_items SET deleted_at=UTC_TIMESTAMP(6), value_json=JSON_QUOTE('') WHERE user_id=? AND id=? AND revision=? AND deleted_at IS NULL"
	args := []any{user, id, input.Revision}
	if c.Request.Method == http.MethodPatch {
		value := strings.TrimSpace(input.Text)
		if value == "" || utf8.RuneCountInString(value) > 1000 {
			respond(c, status.BadRequest, nil)
			return
		}
		value = (consultation.Input{Message: value}).Redacted().Message
		query = "UPDATE memory_items SET value_json=JSON_QUOTE(?), revision=revision+1 WHERE user_id=? AND id=? AND revision=? AND deleted_at IS NULL"
		args = append([]any{value}, args...)
	}
	result, err := m.db.ExecContext(c.Request.Context(), query, args...)
	if err == nil {
		var affected int64
		affected, err = result.RowsAffected()
		if err == nil && affected == 0 {
			var current int64
			err = m.db.QueryRowContext(c.Request.Context(),
				"SELECT revision FROM memory_items WHERE user_id=? AND id=? AND deleted_at IS NULL", user, id).Scan(&current)
			if err == nil {
				err = workspace.ErrConflict
			}
		}
	}
	memoryReply(c, nil, err)
}

func (m *memories) loadContext(ctx context.Context, user int64, conv int64) ([]consultation.Fact, error) {
	if conv == 0 {
		return nil, nil
	}
	items, err := m.items(ctx, user, strconv.FormatInt(conv, 10))
	if err != nil {
		return nil, err
	}
	const recallLimit = 12
	facts := make([]consultation.Fact, 0, min(len(items), recallLimit))
	for i := min(len(items), recallLimit) - 1; i >= 0; i-- {
		item := items[i]
		facts = append(facts, consultation.Fact{MessageID: item.MessageID, Text: item.Text})
	}
	return facts, nil
}

func memoryReply(c *gin.Context, data any, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		err = workspace.ErrMissing
	}
	workspaceReply(c, data, err)
}
