package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"LawQuery/internal/config"
	"LawQuery/internal/controller"
	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/dao/workspace"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/logic/consultation"
	"LawQuery/migrations"
	"LawQuery/pkg/deepseek"
	"LawQuery/pkg/embedding"
	"LawQuery/pkg/officialweb"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
)

const (
	databaseMaxConnections  = 10
	databaseIdleConnections = 5
	redisDialTimeout        = 2 * time.Second
	readHeaderTimeout       = 5 * time.Second
	readTimeout             = 10 * time.Second
	responseGrace           = 7 * time.Second
	idleTimeout             = time.Minute
	shutdownTimeout         = 15 * time.Second
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, logger); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	limits, err := config.LoadAgentLimits()
	if err != nil {
		return err
	}
	var model agent.Model
	provider, err := config.LoadDeepSeek()
	switch {
	case err == nil:
		model = deepseek.New(provider.URL, provider.APIKey, provider.Model, provider.Timeout)
	case !errors.Is(err, config.ErrModelKeyMissing):
		return err
	}
	mysql, err := sql.Open("mysql", cfg.MySQLDSN(false))
	if err != nil {
		return config.DatabaseError("configure MySQL", err)
	}
	defer mysql.Close()
	postgres, err := sql.Open("pgx", cfg.PostgresURL())
	if err != nil {
		return config.DatabaseError("configure PostgreSQL", err)
	}
	defer postgres.Close()

	for _, db := range []*sql.DB{mysql, postgres} {
		db.SetMaxOpenConns(databaseMaxConnections)
		db.SetMaxIdleConns(databaseIdleConnections)
		db.SetConnMaxLifetime(time.Hour)
	}
	cache := redis.NewClient(&redis.Options{
		Addr: cfg.RedisAddr, Password: cfg.RedisPassword, DB: cfg.RedisDB,
		ContextTimeoutEnabled: true, DialTimeout: redisDialTimeout,
	})
	defer cache.Close()
	keyContext, stopKeyLoad := context.WithTimeout(ctx, readTimeout)
	workspaceCache, err := workspace.NewCache(keyContext, mysql, cache)
	stopKeyLoad()
	if err != nil {
		return config.DatabaseError("load workspace key after MySQL migrations", err)
	}

	usage := workspace.NewUsage(mysql)
	repository := corpus.New(mysql)
	profile, apiKey, timeout, embeddingErr := config.LoadEmbedding()
	switch {
	case embeddingErr == nil:
		repository = corpus.NewWithSemantic(mysql, postgres, workspace.MeteredEmbedder{Usage: usage, Embedder: embedding.New(profile, apiKey, timeout)}, profile)
	case !errors.Is(embeddingErr, config.ErrEmbeddingKeyMissing):
		return embeddingErr
	}
	if ranker, err := config.LoadReranker(); err != nil {
		logger.Warn("reranker disabled", "reason", err)
	} else if ranker != nil {
		repository.WithReranker(usage.MeterReranker(ranker))
	}
	if model != nil {
		model = usage.MeterModel(model)
	}
	go func() {
		if err := repository.WarmIndex(ctx); err != nil {
			logger.Warn("lexical index warmup unavailable")
		}
	}()
	service := consultation.New(model, repository, limits, logger).WithApplicabilityReview()
	if os.Getenv("LAWQUERY_WEB_SEARCH") != "off" {
		service.WithWeb(officialweb.New(os.Getenv("BRAVE_SEARCH_API_KEY")))
	}
	router := controller.New(controller.Dependencies{
		MySQL:    migrations.CheckMySQL(mysql),
		Redis:    func(ctx context.Context) error { return cache.Ping(ctx).Err() },
		Postgres: migrations.Check(postgres),
	},
		controller.WithCorpusGraph(repository.Graph),
		controller.WithConsultations(service),
		controller.WithRequestLogger(logger),
		controller.WithSecureCookie(cfg.SecureCookie),
		controller.WithWorkspace(mysql, cache, workspaceCache, limits.Timeout),
	)
	server := &http.Server{
		Addr: ":" + cfg.ServerPort, Handler: router, ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout: readTimeout, WriteTimeout: limits.Timeout + responseGrace, IdleTimeout: idleTimeout,
	}

	stopped := make(chan error, 1)
	go func() {
		logger.Info("listening", "port", cfg.ServerPort)
		stopped <- server.ListenAndServe()
	}()

	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
		if err := <-stopped; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
