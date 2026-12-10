package corpus_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"LawQuery/internal/config"
	"LawQuery/internal/controller"
	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
	"LawQuery/migrations"
	"LawQuery/pkg/embedding"
)

const (
	verifiedDate   = "2026-12-10"
	rentalQuestion = "房东不归还押金怎么办"
	rentalLaw      = "住房租赁条例"
	depositArticle = "10"
)

type exampleEmbedding struct {
	documents, queries atomic.Int32
}

func (e *exampleEmbedding) Embed(_ context.Context, text string, kind embedding.Kind) ([]float32, error) {
	values := make([]float32, embedding.Dimensions)
	if kind == embedding.Query {
		e.queries.Add(1)
		values[0] = 1
	} else {
		e.documents.Add(1)
		if strings.Contains(text, rentalLaw+" · 第10条") {
			values[0] = 1
		} else {
			values[1] = 1
		}
	}
	return values, nil
}

type depositModel struct{}

func (depositModel) Complete(_ context.Context, request agent.Request) (agent.Response, error) {
	message := request.Messages[len(request.Messages)-1]
	var name string
	var arguments []byte
	var err error
	switch message.ToolCallID {
	case "":
		name = "search_statutes"
		arguments, err = json.Marshal(map[string]string{"query": message.Content})
	case "search_statutes":
		var candidates []struct{ ID, Title, Article string }
		if err = json.Unmarshal([]byte(message.Content), &candidates); err != nil {
			return agent.Response{}, err
		}
		for _, candidate := range candidates {
			if candidate.Title == rentalLaw && candidate.Article == depositArticle {
				name = "get_evidence"
				arguments, err = json.Marshal(map[string]string{"id": candidate.ID})
				break
			}
		}
		if name == "" {
			return agent.Response{}, errors.New("deposit article absent in semantic results")
		}
	case "get_evidence":
		name = "submit_answer"
		var source corpus.Citation
		if err = json.Unmarshal([]byte(message.Content), &source); err != nil {
			return agent.Response{}, err
		}
		arguments, err = json.Marshal(map[string]any{"issues": []consultation.Issue{{
			Status: status.Answered, Text: "请先核对住房租赁合同约定和押金扣减原因。", CitationIDs: []string{source.ID},
		}}})
	default:
		return agent.Response{}, errors.New("unexpected verification tool")
	}
	if err != nil {
		return agent.Response{}, err
	}
	return agent.Response{FinishReason: agent.FinishTools, TotalTokens: 64, Message: agent.Message{
		Role: agent.RoleAssistant, ToolCalls: []agent.Call{{
			ID: name, Type: agent.FunctionType, Function: agent.Function{Name: name, Arguments: string(arguments)},
		}},
	}}, nil
}

func TestM2RentalIntegration(t *testing.T) {
	if os.Getenv("LAWQUERY_M2_INTEGRATION") != "1" {
		t.Skip("requires isolated MySQL + PostgreSQL/pgvector test databases")
	}
	cfg, err := config.LoadDatabases()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MySQL.Name != "lawquery_m2_test" || cfg.Postgres.Name != "lawquery_m2_test" {
		t.Fatal("use disposable databases named lawquery_m2_test")
	}
	if err = migrations.Up(cfg); err != nil {
		t.Fatal(err)
	}
	mysql, err := sql.Open("mysql", cfg.MySQLDSN(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mysql.Close() })
	postgres, err := sql.Open("pgx", cfg.PostgresURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { postgres.Close() })
	postgres.SetMaxOpenConns(1)
	corpusFile, err := os.ReadFile("../../../data/corpus/rental.jsonl")
	if err != nil {
		t.Fatal(err)
	}

	profile := embedding.Profile{Endpoint: "https://example.org/embedding", Model: "rental-fixture", Dimensions: embedding.Dimensions}
	encoder := &exampleEmbedding{}
	publisher := corpus.NewPublisher(mysql, postgres)
	options := corpus.ImportOptions{VerifiedOn: verifiedDate, Reviewer: "integration-test", Profile: profile}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	report, err := publisher.Import(ctx, bytes.NewReader(corpusFile), options, encoder)
	if err != nil || report.Documents != 4 || report.Passages != 19 || report.Manifest == "" {
		t.Fatalf("import failed: %+v, %v", report, err)
	}
	firstDocumentCalls := encoder.documents.Load()
	repeat, err := publisher.Import(ctx, bytes.NewReader(corpusFile), options, encoder)
	if err != nil || repeat.ReleaseID != report.ReleaseID || report.Manifest != repeat.Manifest || encoder.documents.Load() != firstDocumentCalls {
		t.Fatalf("idempotent import failed: %+v, %v", repeat, err)
	}
	if err = publisher.Activate(ctx, report.ReleaseID, 0); err != nil {
		t.Fatal(err)
	}

	repository := corpus.NewWithSemantic(mysql, postgres, encoder, profile)
	snapshot, err := repository.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	query := corpus.Query{StatuteName: rentalLaw, Article: "第十条", ApplicableDate: "2025-09-14"}
	sources, err := repository.Find(ctx, snapshot, query)
	if err != nil || len(sources) != 0 {
		t.Fatalf("future rule before its effective date: %+v %v", sources, err)
	}
	query.ApplicableDate = "2025-09-15"
	sources, err = repository.Find(ctx, snapshot, query)
	if err != nil || len(sources) != 1 || sources[0].Article != depositArticle || encoder.queries.Load() != 0 {
		t.Fatalf("exact lookup or date boundary failed: %+v %v", sources, err)
	}
	service := consultation.New(depositModel{}, repository, agent.DefaultLimits(), nil)
	server := httptest.NewServer(controller.New(controller.Dependencies{}, controller.WithConsultations(service)))
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	session, err := client.Get(server.URL + "/api/v1/conversations/current")
	if err != nil {
		t.Fatal(err)
	}
	session.Body.Close()
	if session.StatusCode != http.StatusOK {
		t.Fatalf("conversation returned HTTP %d", session.StatusCode)
	}

	call := func(key, body string) consultation.Result {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/v1/consultations", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var reply struct {
			Code status.Code
			Data consultation.Result
		}
		if err = json.NewDecoder(res.Body).Decode(&reply); err != nil || res.StatusCode != http.StatusOK || reply.Code != status.OK {
			t.Fatalf("consultation HTTP %d: %+v %v", res.StatusCode, reply, err)
		}
		return reply.Data
	}

	exact := call("exact", `{"mode":"source_lookup","statute_name":"住房租赁条例","article":"第十条"}`)
	if exact.Status != status.SourceLookup || len(exact.Citations) != 1 || encoder.queries.Load() != 0 {
		t.Fatalf("source route: %+v", exact)
	}
	answer := call("semantic", `{"message":"`+rentalQuestion+`"}`)
	if answer.Status != status.Answered || len(answer.Citations) != 1 || encoder.queries.Load() != 1 ||
		answer.Citations[0] != exact.Citations[0] || !strings.Contains(answer.Citations[0].Excerpt, "押金") {
		t.Fatalf("semantic grounded answer: %+v, query calls %d", answer, encoder.queries.Load())
	}

	if os.Getenv("LAWQUERY_BROWSER_PACKAGE") != "" {
		command := exec.CommandContext(ctx, "node", "testdata/m2-citations.cjs", server.URL)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("browser citation check: %v\n%s", err, output)
		}
		t.Log(string(output))
	}

	previousOptions := options
	previousOptions.VerifiedOn = "2026-12-09"
	second, err := publisher.Import(ctx, bytes.NewReader(corpusFile), previousOptions, encoder)
	if err != nil || second.ReleaseID == report.ReleaseID {
		t.Fatalf("second snapshot: %+v %v", second, err)
	}
	if err := publisher.Activate(ctx, second.ReleaseID, 0); err == nil {
		t.Fatal("publication accepted a stale active release")
	}
	if err := publisher.Activate(ctx, second.ReleaseID, report.ReleaseID); err != nil {
		t.Fatal(err)
	}
	if sources, err := repository.Find(ctx, snapshot, query); err != nil || len(sources) != 1 ||
		sources[0].VersionID != exact.Citations[0].VersionID {
		t.Fatalf("an already pinned lookup followed the new release: %+v %v", sources, err)
	}
	version := exact.Citations[0].VersionID
	if _, err := mysql.ExecContext(ctx, "UPDATE document_versions SET withdrawn_at = UTC_TIMESTAMP(6) WHERE id = ?", version); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := mysql.Exec("UPDATE document_versions SET withdrawn_at = NULL WHERE id = ?", version); err != nil {
			t.Error(err)
		}
	})
	if err := publisher.Activate(ctx, report.ReleaseID, second.ReleaseID); err == nil {
		t.Fatal("rollback accepted a withdrawn source")
	}
	if found, err := repository.Find(ctx, snapshot, corpus.Query{Keyword: rentalQuestion}); err != nil || len(found) != 0 {
		t.Fatalf("withdrawn passage leaked from a pinned vector index: %+v %v", found, err)
	}
	if _, err := mysql.ExecContext(ctx, "UPDATE document_versions SET withdrawn_at = NULL WHERE id = ?", version); err != nil {
		t.Fatal(err)
	}
	if err := publisher.Activate(ctx, report.ReleaseID, second.ReleaseID); err != nil {
		t.Fatal(err)
	}
}
