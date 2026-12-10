package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"LawQuery/internal/config"
	"LawQuery/internal/dao/corpus"
	"LawQuery/pkg/embedding"
	_ "github.com/jackc/pgx/v5/stdlib"
)

const corpusMaintenanceTimeout = 10 * time.Minute

func corpusCommand(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: lawqueryctl corpus validate|import|publish|rollback")
	}
	ctx, cancel := context.WithTimeout(ctx, corpusMaintenanceTimeout)
	defer cancel()
	switch args[0] {
	case "validate", "import":
		return importCorpus(ctx, args[0], args[1:])
	case "publish", "rollback":
		return activateCorpus(ctx, args[0], args[1:])
	default:
		return errors.New("usage: lawqueryctl corpus validate|import|publish|rollback")
	}
}

func importCorpus(ctx context.Context, action string, args []string) error {
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	path := flags.String("file", "", "UTF-8 JSONL source file")
	verifiedOn := flags.String("verified-on", "", "last verified civil date, YYYY-MM-DD")
	reviewer := flags.String("reviewer", "", "reviewer who checked the source")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *path == "" || *verifiedOn == "" {
		return errors.New("请提供 --file 和 --verified-on")
	}
	file, err := os.Open(*path)
	if err != nil {
		return err
	}
	defer file.Close()
	if action == "validate" {
		report, err := corpus.Validate(file, *verifiedOn)
		return printReport(report, err)
	}
	if *reviewer == "" {
		return errors.New("导入审核资料时请提供 --reviewer")
	}
	profile, key, timeout, err := config.LoadEmbedding()
	if err != nil {
		return err
	}
	return withPublisher(func(publisher *corpus.Publisher) error {
		client := embedding.New(profile, key, timeout)
		report, err := publisher.Import(ctx, file, corpus.ImportOptions{
			VerifiedOn: *verifiedOn, Reviewer: *reviewer, Profile: profile,
		}, client)
		return printReport(report, err)
	})
}

func printReport(report corpus.ImportReport, operation error) error {
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		return err
	}
	return operation
}

func activateCorpus(ctx context.Context, action string, args []string) error {
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	release := flags.Int64("release", 0, "ready snapshot to activate")
	active := flags.Int64("expect-active", -1, "current snapshot ID, or 0 if none")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *release <= 0 || *active < 0 {
		return errors.New("请提供 --release 和 --expect-active（首次发布填 0）")
	}
	return withPublisher(func(publisher *corpus.Publisher) error {
		if err := publisher.Activate(ctx, *release, *active); err != nil {
			return err
		}
		fmt.Printf("active corpus release: %d\n", *release)
		return nil
	})
}

func withPublisher(run func(*corpus.Publisher) error) error {
	databases, err := config.LoadDatabases()
	if err != nil {
		return err
	}
	mysql, err := sql.Open("mysql", databases.MySQLDSN(false))
	if err != nil {
		return config.DatabaseError("configure MySQL", err)
	}
	defer mysql.Close()
	postgres, err := sql.Open("pgx", databases.PostgresURL())
	if err != nil {
		return config.DatabaseError("configure PostgreSQL", err)
	}
	defer postgres.Close()
	return run(corpus.NewPublisher(mysql, postgres))
}
