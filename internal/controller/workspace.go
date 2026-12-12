package controller

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"LawQuery/internal/dao/workspace"
	"LawQuery/internal/status"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

const (
	conversationsPath    = "/api/v1/conversations"
	workspaceReadRate    = 90
	workspaceWriteRate   = 30
	workspaceReadTimeout = 4 * time.Second
	workspaceFinishTime  = 4 * time.Second
	workspaceRunGrace    = 6 * time.Second
	stopPollInterval     = 400 * time.Millisecond
	promptRecentTurns    = 6
)

type workspaceConfig struct {
	db      *sql.DB
	redis   *redis.Client
	cache   *workspace.Cache
	timeout time.Duration
}

func WithWorkspace(db *sql.DB, redisClient *redis.Client, cache *workspace.Cache, timeout time.Duration) Option {
	return func(options *Options) {
		options.workspace = &workspaceConfig{db: db, redis: redisClient, cache: cache, timeout: timeout}
	}
}

type workspaceHTTP struct {
	auth     *identities
	memories *memories
	account  *workspace.Account
	guest    *workspace.Guest
	cache    *workspace.Cache
	service  Consultant
	timeout  time.Duration
	slots    chan struct{}
}

func registerWorkspace(router *gin.Engine, options Options) {
	cfg := options.workspace
	auth := newIdentities(cfg.db, cfg.redis, options.SecureCookie)
	memory := newMemories(cfg.db, cfg.redis, auth)
	h := &workspaceHTTP{
		auth: auth, memories: memory, account: workspace.NewAccount(cfg.db, cfg.cache),
		guest: workspace.NewGuest(cfg.cache), cache: cfg.cache, service: options.Consultant,
		timeout: cfg.timeout, slots: make(chan struct{}, maxConcurrentRuns),
	}
	auth.register(router)
	memory.register(router)
	origin := checkSameOrigin()
	const visitors = "/api/v1/visitor/conversations"
	router.GET(visitors, h.visitorConversations)
	router.POST(visitors, origin, h.visitorConversations)
	router.GET(visitors+"/:id", h.visitorConversations)
	router.DELETE(visitors+"/:id", origin, h.visitorConversations)
	router.GET(conversationPath, h.current)
	router.DELETE(conversationPath, origin, h.clear)
	router.GET(conversationsPath, h.list)
	router.POST(conversationsPath, origin, h.create)
	router.GET(conversationsPath+"/:id", h.get)
	router.DELETE(conversationsPath+"/:id", origin, h.delete)
	router.POST(consultationPath, origin, h.submit)
	router.POST(cancelPath, origin, h.cancel)
}

func (h *workspaceHTTP) authorize(
	c *gin.Context, ctx context.Context, create, write, account bool,
) (identity, string, bool) {
	who, code := h.auth.resolve(c, create)
	if code != status.OK {
		respond(c, code, nil)
		return identity{}, "", false
	}
	if account && who.UserID == 0 {
		respond(c, status.Forbidden, nil)
		return identity{}, "", false
	}
	if write && !h.auth.canWrite(c, who) {
		respond(c, status.Forbidden, nil)
		return identity{}, "", false
	}
	subject := h.cache.Subject("visitor:" + who.Visitor)
	if who.UserID != 0 {
		subject = h.account.UserSubject(who.UserID)
	}
	dimension, maximum := "read", workspaceReadRate
	if write {
		dimension, maximum = "write", workspaceWriteRate
	}
	if err := h.cache.Limit(ctx, dimension, subject, maximum, rateWindow); err != nil {
		workspaceError(c, err)
		return identity{}, "", false
	}
	return who, subject, true
}

func workspaceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, workspace.ErrLimited):
		limit(c)
	case errors.Is(err, workspace.ErrMissing):
		respond(c, status.NotFound, nil)
	case errors.Is(err, workspace.ErrConflict):
		respond(c, status.IdempotencyConflict, nil)
	case errors.Is(err, workspace.ErrBusy):
		respond(c, status.RunInProgress, nil)
	default:
		respond(c, status.Unavailable, nil)
	}
}

func workspaceReply(c *gin.Context, data any, err error) {
	if err != nil {
		workspaceError(c, err)
		return
	}
	respond(c, status.OK, data)
}

func numericID(value string) bool {
	id, err := strconv.ParseInt(value, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == value
}

func (h *workspaceHTTP) current(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), workspaceReadTimeout)
	defer cancel()
	who, subject, ok := h.authorize(c, ctx, true, false, false)
	if !ok {
		return
	}
	if who.UserID != 0 {
		view, err := h.account.Current(ctx, who.UserID)
		workspaceReply(c, view, err)
		return
	}
	view, err := h.guest.Current(ctx, subject, who.Expires)
	workspaceReply(c, view, err)
}

func (h *workspaceHTTP) clear(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), workspaceReadTimeout)
	defer cancel()
	who, subject, ok := h.authorize(c, ctx, false, true, false)
	if !ok {
		return
	}
	if who.UserID != 0 {
		respond(c, status.BadRequest, nil)
		return
	}
	if err := h.guest.Delete(ctx, subject, who.Expires); err != nil {
		workspaceError(c, err)
		return
	}
	next, code := h.auth.replaceVisitor(c, who)
	if code != status.OK {
		respond(c, code, nil)
		return
	}
	view, err := h.guest.Current(ctx, h.cache.Subject("visitor:"+next.Visitor), next.Expires)
	workspaceReply(c, view, err)
}

func (h *workspaceHTTP) list(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), workspaceReadTimeout)
	defer cancel()
	who, _, ok := h.authorize(c, ctx, false, false, true)
	if !ok {
		return
	}
	before := c.Query("before")
	if before != "" && !numericID(before) {
		respond(c, status.BadRequest, nil)
		return
	}
	list, err := h.account.List(ctx, who.UserID, before)
	workspaceReply(c, list, err)
}

func (h *workspaceHTTP) create(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), workspaceReadTimeout)
	defer cancel()
	who, _, ok := h.authorize(c, ctx, false, true, true)
	if !ok {
		return
	}
	view, err := h.account.Create(ctx, who.UserID)
	workspaceReply(c, view, err)
}

func (h *workspaceHTTP) get(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), workspaceReadTimeout)
	defer cancel()
	who, _, ok := h.authorize(c, ctx, false, false, true)
	if !ok {
		return
	}
	id := c.Param("id")
	if !numericID(id) {
		respond(c, status.NotFound, nil)
		return
	}
	view, err := h.account.View(ctx, who.UserID, id)
	workspaceReply(c, view, err)
}

func (h *workspaceHTTP) delete(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), workspaceReadTimeout)
	defer cancel()
	who, _, ok := h.authorize(c, ctx, false, true, true)
	if !ok {
		return
	}
	id := c.Param("id")
	if !numericID(id) {
		respond(c, status.NotFound, nil)
		return
	}
	workspaceReply(c, nil, h.account.Delete(ctx, who.UserID, id))
}

func (h *workspaceHTTP) visitorConversations(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), workspaceReadTimeout)
	defer cancel()
	write := c.Request.Method != http.MethodGet
	who, subject, ok := h.authorize(c, ctx, false, write, false)
	if !ok {
		return
	}
	if who.UserID != 0 {
		respond(c, status.Forbidden, nil)
		return
	}
	id := c.Param("id")
	if write {
		view, err := h.guest.ChangeConversation(ctx, subject, who.Expires, id)
		workspaceReply(c, view, err)
		return
	}
	view, items, err := h.guest.Views(ctx, subject, who.Expires, id)
	if id == "" {
		workspaceReply(c, workspace.List{Items: items}, err)
		return
	}
	workspaceReply(c, view, err)
}
