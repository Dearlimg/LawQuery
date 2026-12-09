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
	"LawQuery/migrations"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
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
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(5)
		db.SetConnMaxLifetime(time.Hour)
	}
	cache := redis.NewClient(&redis.Options{
		Addr: cfg.RedisAddr, Password: cfg.RedisPassword, DB: cfg.RedisDB,
		ContextTimeoutEnabled: true, DialTimeout: 2 * time.Second,
	})
	defer cache.Close()

	router := controller.New(controller.Dependencies{
		MySQL:    migrations.Check(mysql),
		Redis:    func(ctx context.Context) error { return cache.Ping(ctx).Err() },
		Postgres: migrations.Check(postgres),
	})
	server := &http.Server{
		Addr: ":" + cfg.ServerPort, Handler: router, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: time.Minute,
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
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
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
