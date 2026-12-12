package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"time"

	"LawQuery/internal/config"
	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/dao/vector"
	"LawQuery/pkg/embedding"
	_ "github.com/jackc/pgx/v5/stdlib"
)

const corpusMaintenanceTimeout = 10 * time.Minute

func corpusCommand(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: lawqueryctl corpus validate|import|publish|rollback|query")
	}
	ctx, cancel := context.WithTimeout(ctx, corpusMaintenanceTimeout)
	defer cancel()
	switch args[0] {
	case "validate", "import":
		return importCorpus(ctx, args[0], args[1:])
	case "publish", "rollback":
		return activateCorpus(ctx, args[0], args[1:])
	case "query":
		return queryCorpus(ctx, args[1:])
	default:
		return errors.New("usage: lawqueryctl corpus validate|import|publish|rollback|query")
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
	return withCorpusDatabases(func(mysql, postgres *sql.DB) error {
		return run(corpus.NewPublisher(mysql, postgres))
	})
}

func queryCorpus(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("query", flag.ContinueOnError)
	var query corpus.Query
	flags.StringVar(&query.StatuteName, "name", "", "official statute name or alias")
	flags.StringVar(&query.Article, "article", "", "article number")
	flags.StringVar(&query.Keyword, "query", "", "natural-language search")
	flags.StringVar(&query.ApplicableDate, "on", "", "applicable date, YYYY-MM-DD")
	diagnostics := flags.Bool("vector-only", false, "return verified vector hits and distances without literal fallback")
	maxDistance := flags.Float64("max-distance", vector.DefaultMaxCosineDistance, "maximum cosine distance in vector-only mode")
	if err := flags.Parse(args); err != nil {
		return err
	}
	exact := query.StatuteName != "" && query.Article != "" && query.Keyword == ""
	semantic := query.Keyword != "" && query.StatuteName == "" && query.Article == ""
	if flags.NArg() != 0 || (!exact && !semantic) {
		return errors.New("查询须提供 --name 和 --article，或单独提供 --query")
	}
	if (*diagnostics && !semantic) || (*maxDistance != vector.DefaultMaxCosineDistance && !*diagnostics) {
		return errors.New("--vector-only 需要 --query，--max-distance 仅适用于 --vector-only")
	}
	if *diagnostics {
		if math.IsNaN(*maxDistance) || *maxDistance < 0 || *maxDistance > 2 {
			return errors.New("--max-distance 须在 0 至 2 之间")
		}
		query.VectorDiagnostics = &corpus.VectorDiagnostics{MaxDistance: *maxDistance}
	}
	return withCorpusDatabases(func(mysql, postgres *sql.DB) error {
		repository := corpus.New(mysql)
		if semantic {
			profile, key, timeout, err := config.LoadEmbedding()
			if err == nil {
				repository = corpus.NewWithSemantic(mysql, postgres, embedding.New(profile, key, timeout), profile)
			} else if *diagnostics || !errors.Is(err, config.ErrEmbeddingKeyMissing) {
				return err
			}
		}
		snapshot, err := repository.Active(ctx)
		if err != nil {
			return err
		}
		started := time.Now()
		citations, err := repository.Find(ctx, snapshot, query)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(struct {
			ReleaseID       string            `json:"release_id"`
			VerifiedOn      string            `json:"verified_on"`
			Citations       []corpus.Citation `json:"citations"`
			VectorElapsedMS *float64          `json:"vector_elapsed_ms,omitempty"`
		}{
			ReleaseID: snapshot.ID, VerifiedOn: snapshot.VerifiedOn, Citations: citations,
			VectorElapsedMS: elapsedVectorSearch(*diagnostics, started),
		})
	})
}

func elapsedVectorSearch(diagnostics bool, started time.Time) *float64 {
	if !diagnostics {
		return nil
	}
	elapsedMS := float64(time.Since(started)) / float64(time.Millisecond)
	return &elapsedMS
}

func withCorpusDatabases(run func(mysql, postgres *sql.DB) error) error {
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
	return run(mysql, postgres)
}
