package controller

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/status"
	"LawQuery/internal/web"
	"github.com/gin-gonic/gin"
)

const healthTimeout = 2 * time.Second

type Dependencies struct {
	MySQL    func(context.Context) error
	Redis    func(context.Context) error
	Postgres func(context.Context) error
}

type graphLoader func(context.Context) (corpus.Graph, error)

func WithCorpusGraph(load graphLoader) Option {
	return func(o *Options) { o.graph = load }
}

func WithRequestLogger(logger *slog.Logger) Option {
	return func(o *Options) { o.requestLogger = logger }
}

// 仅记录匹配的 API 路由模板。SSE 耗时包含整个连接生命周期。
func requestTiming(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		route := c.FullPath()
		if !strings.HasPrefix(route, "/api/") {
			c.Next()
			return
		}
		start := time.Now()
		c.Next()
		logger.InfoContext(c.Request.Context(), "http_request", "route", route, "method", c.Request.Method,
			"http_status", c.Writer.Status(), "stream", strings.HasPrefix(c.Writer.Header().Get("Content-Type"), consultationEventStream),
			"disconnected", c.Request.Context().Err() != nil, "elapsed_us", time.Since(start).Microseconds())
	}
}

func New(deps Dependencies, opts ...Option) *gin.Engine {
	var options Options
	for _, apply := range opts {
		apply(&options)
	}
	router := gin.New()
	router.HandleMethodNotAllowed = true
	router.RedirectTrailingSlash = false
	if options.requestLogger != nil {
		router.Use(requestTiming(options.requestLogger))
	}
	router.Use(requestMetadata, gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) {
		c.Abort()
		respond(c, status.InternalError, nil)
	}))
	_ = router.SetTrustedProxies(nil)
	router.NoRoute(func(c *gin.Context) { respond(c, status.NotFound, nil) })
	router.NoMethod(func(c *gin.Context) { respond(c, status.MethodNotAllowed, nil) })
	web.Register(router)
	if options.graph != nil {
		router.GET("/api/v1/corpus/graph", func(c *gin.Context) {
			const graphTimeout = 6 * time.Second
			ctx, cancel := context.WithTimeout(c.Request.Context(), graphTimeout)
			defer cancel()
			graph, err := options.graph(ctx)
			if err != nil {
				respond(c, status.Unavailable, nil)
				return
			}
			respond(c, status.OK, graph)
		})
	}
	if options.workspace == nil {
		registerConsultations(router, options)
	} else {
		registerWorkspace(router, options)
	}
	router.GET("/health/live", func(c *gin.Context) {
		respond(c, status.OK, nil)
	})
	router.GET("/health/ready", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), healthTimeout)
		defer cancel()

		var mysql, redis, postgres bool
		probe := func(check func(context.Context) error) bool { return check != nil && check(ctx) == nil }
		var group sync.WaitGroup
		group.Go(func() { mysql = probe(deps.MySQL) })
		group.Go(func() { redis = probe(deps.Redis) })
		group.Go(func() { postgres = probe(deps.Postgres) })
		group.Wait()

		code := status.OK
		if !mysql || !redis {
			code = status.Unavailable
		} else if !postgres {
			code = status.Degraded
		}
		respond(c, code, gin.H{"dependencies": gin.H{"mysql": mysql, "redis": redis, "postgres": postgres}})
	})

	return router
}
