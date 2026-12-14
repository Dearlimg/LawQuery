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

const (
	memoryProposalTTL     = 10 * time.Minute
	maxMemoryRunes        = 1000
	memoryPageSize        = 100
	factRecallLimit       = 12
	preferenceRecallLimit = 4
)

type memories struct {
	db    *sql.DB
	redis *redis.Client
	auth  *identities
}

type memoryItem = workspace.MemoryItem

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
		c.Header("Cache-Control", "no-store")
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
	if item.Scope == "" {
		item.Scope = consultation.ConversationMemory
	}
	ctx := c.Request.Context()
	var source string
	err := m.db.QueryRowContext(ctx, `
SELECT JSON_UNQUOTE(JSON_EXTRACT(m.content, '$.text'))
FROM messages m JOIN consultation_runs r ON r.id=m.run_id AND r.user_id=m.user_id
WHERE m.user_id=? AND m.conversation_id=? AND m.id=? AND m.role='user'
 AND r.route='agent' AND r.status='completed'`,
		user, item.ConversationID, item.MessageID,
	).Scan(&source)
	if err != nil {
		memoryReply(c, nil, err)
		return
	}
	item.Text = strings.TrimSpace(item.Text)
	switch item.Scope {
	case consultation.ConversationMemory:
		item.Kind = "fact"
		if item.Text == "" {
			item.Text = source
		}
	case consultation.AccountMemory:
		invalidText := item.Text == "" || utf8.RuneCountInString(item.Text) > consultation.MaxPreferenceRunes
		if !consultation.IsPreference(item.Kind) || invalidText {
			respond(c, status.BadRequest, nil)
			return
		}
	default:
		respond(c, status.BadRequest, nil)
		return
	}
	if !strings.Contains(source, item.Text) {
		respond(c, status.BadRequest, nil)
		return
	}
	item.Text = (consultation.Input{Message: item.Text}).Redacted().Message
	item.ID = workspace.ID()
	item.Revision = 0
	proposal := workspace.MemoryProposal{MemoryItem: item}
	var previous *memoryItem
	if item.Scope == consultation.AccountMemory {
		previous, err = workspace.CurrentPreference(ctx, m.db, user, item.Kind)
		if err != nil {
			memoryReply(c, nil, err)
			return
		}
		if previous != nil {
			proposal.PreviousID = previous.ID
			proposal.PreviousRevision = previous.Revision
		}
	}
	raw, err := json.Marshal(proposal)
	if err == nil {
		key := proposalKey(accountMemorySubject(user), item.ID)
		err = m.redis.Set(ctx, key, raw, memoryProposalTTL).Err()
	}
	memoryReply(c, struct {
		memoryItem
		Previous *memoryItem `json:"previous,omitempty"`
	}{memoryItem: item, Previous: previous}, err)
}

func accountMemorySubject(user int64) string {
	return strconv.FormatInt(user, 10)
}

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
	key := proposalKey(accountMemorySubject(user), hex.EncodeToString(id))
	raw, err := m.redis.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		item, err := workspace.ConfirmedMemory(ctx, m.db, user, id)
		memoryReply(c, item, err)
		return
	}
	if err != nil {
		memoryReply(c, nil, err)
		return
	}
	var proposal workspace.MemoryProposal
	if err := json.Unmarshal(raw, &proposal); err != nil {
		memoryReply(c, nil, err)
		return
	}
	// Proposals issued before account preferences were always conversation facts.
	if proposal.Scope == "" {
		proposal.Scope = consultation.ConversationMemory
		proposal.Kind = "fact"
	}
	item, err := workspace.ConfirmMemory(ctx, m.db, user, id, proposal)
	if err == nil {
		_ = m.redis.Del(ctx, key).Err()
	}
	memoryReply(c, item, err)
}

func (m *memories) list(c *gin.Context, user int64) {
	conv, scope := c.Query("conversation_id"), c.Query("scope")
	if conv != "" && scope == "" {
		scope = consultation.ConversationMemory
	}
	validScope := scope == "" || scope == consultation.AccountMemory || scope == consultation.ConversationMemory
	invalidFilter := conv != "" && (!numericID(conv) || scope != consultation.ConversationMemory)
	if !validScope || invalidFilter {
		respond(c, status.BadRequest, nil)
		return
	}
	filter := workspace.MemoryFilter{Scope: scope, Conversation: conv, Limit: memoryPageSize}
	items, err := workspace.Memories(
		c.Request.Context(),
		m.db,
		user,
		filter,
	)
	memoryReply(c, gin.H{"items": items}, err)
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
		if value == "" || utf8.RuneCountInString(value) > maxMemoryRunes {
			respond(c, status.BadRequest, nil)
			return
		}
		value = (consultation.Input{Message: value}).Redacted().Message
		if utf8.RuneCountInString(value) > consultation.MaxPreferenceRunes {
			var scope string
			err := m.db.QueryRowContext(c.Request.Context(),
				"SELECT scope FROM memory_items WHERE user_id=? AND id=? AND deleted_at IS NULL",
				user, id,
			).Scan(&scope)
			if err != nil {
				memoryReply(c, nil, err)
				return
			}
			if scope == consultation.AccountMemory {
				respond(c, status.BadRequest, nil)
				return
			}
		}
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

func (m *memories) loadContext(ctx context.Context, user int64, conv string, run *consultation.PreparedRun) error {
	preferences, err := workspace.Memories(
		ctx,
		m.db,
		user,
		workspace.MemoryFilter{Scope: consultation.AccountMemory, Limit: preferenceRecallLimit},
	)
	if err != nil {
		return err
	}
	run.SignedIn = true
	run.Preferences = make([]consultation.Preference, 0, len(preferences))
	for i := len(preferences) - 1; i >= 0; i-- {
		run.Preferences = append(run.Preferences, consultation.Preference{
			Kind: preferences[i].Kind,
			Text: preferences[i].Text,
		})
	}
	if conv == "" {
		return nil
	}
	facts, err := workspace.Memories(ctx, m.db, user, workspace.MemoryFilter{
		Scope: consultation.ConversationMemory, Conversation: conv, Limit: factRecallLimit,
	})
	if err != nil {
		return err
	}
	run.Facts = make([]consultation.Fact, 0, len(facts))
	for i := len(facts) - 1; i >= 0; i-- {
		item := facts[i]
		run.Facts = append(run.Facts, consultation.Fact{MessageID: item.MessageID, Text: item.Text})
	}
	return nil
}

func memoryReply(c *gin.Context, data any, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		err = workspace.ErrMissing
	}
	workspaceReply(c, data, err)
}
