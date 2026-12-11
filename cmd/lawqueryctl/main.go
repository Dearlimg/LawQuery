package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"LawQuery/internal/config"
	"LawQuery/migrations"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	switch {
	case slices.Equal(args, []string{"migrate", "up"}):
		cfg, err := config.LoadDatabases()
		if err != nil {
			return err
		}
		if err = migrations.Up(cfg); err != nil {
			return err
		}
		fmt.Println("MySQL and PostgreSQL schemas are current")
		return nil
	case slices.Equal(args, []string{"model", "smoke"}):
		return smokeModel(ctx)
	case slices.Equal(args, []string{"stream", "probe"}):
		return streamProbe(ctx, false)
	case slices.Equal(args, []string{"stream", "probe", "live"}):
		return streamProbe(ctx, true)
	case len(args) > 0 && args[0] == "corpus":
		return corpusCommand(ctx, args[1:])
	default:
		return errors.New("usage: lawqueryctl migrate up | model smoke | stream probe [live] | corpus validate|import|publish|rollback|query")
	}
}
