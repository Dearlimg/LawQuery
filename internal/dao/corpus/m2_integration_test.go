package corpus_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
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
	historicalLaw  = "验收样例法规"
	transitionLaw  = "验收样例过渡规定"
	caseTitleMark  = "《学法典读案例答问题》"
	faqTitleMark   = "负责人就《住房租赁条例》答记者问"
)

type exampleEmbedding struct {
	documents, queries atomic.Int32
	interrupt          error
	invalidVector      bool
}

func (e *exampleEmbedding) Embed(_ context.Context, text string, kind embedding.Kind) ([]float32, error) {
	dimension := 1
	if kind == embedding.Query {
		e.queries.Add(1)
		switch text {
		case rentalQuestion:
			dimension = 0
		case "租赁案例召回夹具":
			dimension = 2
		case "租赁问答召回夹具":
			dimension = 3
		case "修订条文召回夹具":
			dimension = 4
		case transitionLaw:
			dimension = 5
		case "劳动仲裁申请材料与身份证明":
			dimension = 6
		case "讨薪被殴打如何报警并申请伤情鉴定":
			dimension = 7
		case "殴打他人的治安处罚":
			dimension = 8
		}
	} else {
		if e.documents.Add(1) == 2 {
			if e.interrupt != nil {
				return nil, e.interrupt
			}
			if e.invalidVector {
				return []float32{1}, nil
			}
		}
		switch {
		case strings.HasPrefix(text, rentalLaw+" · 第10条"):
			dimension = 0
		case strings.HasPrefix(text, caseTitleMark):
			dimension = 2
		case strings.Contains(text, faqTitleMark):
			dimension = 3
		case strings.HasPrefix(text, historicalLaw+" · 第2条"):
			dimension = 4
		case strings.HasPrefix(text, transitionLaw):
			dimension = 5
		case strings.HasPrefix(text, "劳动人事争议仲裁办案规则 · 第29条"):
			dimension = 6
		case strings.HasPrefix(text, "公安机关办理伤害案件规定"):
			dimension = 7
		case strings.HasPrefix(text, "中华人民共和国治安管理处罚法"):
			dimension = 8
		}
	}
	values := make([]float32, embedding.Dimensions)
	values[dimension] = 1
	return values, nil
}

type depositModel struct{ calls atomic.Int32 }

func (m *depositModel) Complete(_ context.Context, request agent.Request) (agent.Response, error) {
	m.calls.Add(1)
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

	profile := embedding.Profile{
		Endpoint: "https://example.org/embedding", Model: "rental-fixture-" + rand.Text(), Dimensions: embedding.Dimensions,
	}
	encoder := &exampleEmbedding{}
	publisher := corpus.NewPublisher(mysql, postgres)
	options := corpus.ImportOptions{VerifiedOn: verifiedDate, Reviewer: "integration-test", Profile: profile}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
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
	var initialActive int64
	if err := mysql.QueryRowContext(ctx, `
SELECT COALESCE(release_id, 0) FROM active_corpus_release WHERE singleton_id = 1`).Scan(&initialActive); err != nil {
		t.Fatal(err)
	}
	if err = publisher.Activate(ctx, report.ReleaseID, initialActive); err != nil {
		t.Fatal(err)
	}

	repository := corpus.NewWithSemantic(mysql, postgres, encoder, profile)
	snapshot, err := repository.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("CasesWithoutVectors", func(t *testing.T) {
		repo := corpus.New(mysql)
		if count, err := repo.CaseCount(ctx, snapshot); err != nil || count != 1 {
			t.Fatalf("case count %d: %v", count, err)
		}
		found, err := repo.SearchCases(ctx, snapshot, "房东退还押金")
		if err != nil || len(found) != 1 {
			t.Fatalf("case search: %+v %v", found, err)
		}
		c := found[0]
		identified := c.DocumentType == corpus.DocumentCase && c.ID != "" && c.VersionID != ""
		located := c.SourceURL != "" && c.EndByte-c.StartByte == len(c.Excerpt)
		if !identified || !located || !strings.Contains(c.Excerpt, "退还押金") {
			t.Fatalf("case citation: %+v", c)
		}
		if hits, err := repo.SearchCases(ctx, snapshot, "拖欠工资"); err != nil || len(hits) != 0 {
			t.Fatalf("unrelated case: %+v %v", hits, err)
		}
	})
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
	model := &depositModel{}
	service := consultation.New(model, repository, agent.DefaultLimits(), nil)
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
	if exact.Status != status.SourceLookup || len(exact.Citations) != 1 || encoder.queries.Load() != 0 || model.calls.Load() != 0 {
		t.Fatalf("source route: %+v", exact)
	}
	answer := call("semantic", `{"message":"`+rentalQuestion+`"}`)
	if answer.Status != status.Answered || len(answer.Citations) != 1 || encoder.queries.Load() != 1 ||
		answer.Citations[0] != exact.Citations[0] || !strings.Contains(answer.Citations[0].Excerpt, "押金") {
		t.Fatalf("semantic grounded answer: %+v, query calls %d", answer, encoder.queries.Load())
	}

	for _, fixture := range []struct{ kind, keyword, title string }{
		{kind: corpus.DocumentStatute, keyword: rentalQuestion, title: rentalLaw},
		{kind: corpus.DocumentCase, keyword: "租赁案例召回夹具", title: caseTitleMark},
		{kind: corpus.DocumentFAQ, keyword: "租赁问答召回夹具", title: faqTitleMark},
	} {
		t.Run(fixture.kind, func(t *testing.T) {
			found, err := repository.Find(ctx, snapshot, corpus.Query{Keyword: fixture.keyword})
			if err != nil || len(found) == 0 {
				t.Fatalf("semantic lookup: %+v %v", found, err)
			}
			for _, citation := range found {
				if citation.DocumentType != fixture.kind || !strings.Contains(citation.Title, fixture.title) {
					t.Fatalf("unexpected semantic candidate: %+v", citation)
				}
			}
		})
	}

	history, err := os.ReadFile("testdata/m2-history.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	candidate := bytes.Join([][]byte{corpusFile, history}, []byte("\n"))
	assertUnpublished := func(release int64) {
		t.Helper()
		if err := publisher.Activate(ctx, release, report.ReleaseID); err == nil {
			t.Fatal("publication accepted an interrupted build")
		}
		var count int
		if err := postgres.QueryRowContext(ctx, `SELECT COUNT(*) FROM passage_vectors WHERE release_id = $1`, release).
			Scan(&count); err != nil || count != 0 {
			t.Fatalf("interrupted build persisted %d vectors: %v", count, err)
		}
		current, err := repository.Active(ctx)
		if err != nil || current != snapshot {
			t.Fatalf("interrupted build changed active snapshot: %+v %v", current, err)
		}
		found, err := repository.Find(ctx, current, corpus.Query{Keyword: rentalQuestion})
		expected := exact.Citations[0]
		expected.Topic = "rental" // Topic is internal metadata omitted from HTTP responses.
		if err != nil || len(found) != 1 || found[0] != expected {
			t.Fatalf("prior active snapshot is unqueryable: %+v %v", found, err)
		}
	}
	interrupted := errors.New("fixture embedding interrupted after one completed document")
	fault := &exampleEmbedding{interrupt: interrupted}
	partial, err := publisher.Import(ctx, bytes.NewReader(candidate), options, fault)
	missingCandidate := partial.ReleaseID <= 0 || partial.ReleaseID == report.ReleaseID || partial.Manifest == ""
	if !errors.Is(err, interrupted) || fault.documents.Load() != 2 || missingCandidate {
		t.Fatalf("expected interrupted candidate build: %+v %v", partial, err)
	}
	assertUnpublished(partial.ReleaseID)

	// The first vector is inserted before validation of the malformed second one rolls the transaction back.
	malformed, err := publisher.Import(ctx, bytes.NewReader(candidate), options, &exampleEmbedding{invalidVector: true})
	if err == nil || !strings.Contains(err.Error(), "vector dimensions") || malformed.ReleaseID != partial.ReleaseID {
		t.Fatalf("expected vector write rollback: %+v %v", malformed, err)
	}
	assertUnpublished(malformed.ReleaseID)

	second, err := publisher.Import(ctx, bytes.NewReader(candidate), options, encoder)
	if err != nil || second.ReleaseID != partial.ReleaseID || second.Manifest != partial.Manifest || second.Passages != 24 {
		t.Fatalf("second snapshot after retry: %+v %v", second, err)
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
	current, err := repository.Active(ctx)
	if err != nil || current.ID != strconv.FormatInt(second.ReleaseID, 10) {
		t.Fatalf("retried snapshot did not become active: %+v %v", current, err)
	}
	const precedingArticle = "第一条　这是验收夹具。\n"
	const oldExcerpt = "第二条　旧版要求七日内办理。"
	const newExcerpt = "第二条　新版要求三日内办理。"
	type browserLookup struct {
		Date string `json:"date"`
		corpus.Citation
	}
	browserHistory := []browserLookup{}
	for _, fixture := range []struct{ date, version, excerpt, url string }{
		{date: "2025-06-30", version: "old", excerpt: oldExcerpt, url: "https://example.org/m2-fixture/old"},
		{date: "2025-07-01", version: "new", excerpt: newExcerpt, url: "https://example.org/m2-fixture/new"},
		{date: "2025-07-02", version: "new", excerpt: newExcerpt, url: "https://example.org/m2-fixture/new"},
	} {
		beforeQueries, beforeModel := encoder.queries.Load(), model.calls.Load()
		result := call("history-"+fixture.date, fmt.Sprintf(
			`{"mode":"source_lookup","statute_name":%q,"article":"第二条","applicable_date":%q}`,
			historicalLaw, fixture.date,
		))
		if result.Status != status.SourceLookup || len(result.Citations) != 1 {
			t.Fatalf("%s historical exact lookup: %+v", fixture.date, result)
		}
		if encoder.queries.Load() != beforeQueries || model.calls.Load() != beforeModel {
			t.Fatalf("%s historical exact lookup used a model", fixture.date)
		}
		citation := result.Citations[0]
		var version string
		if err := mysql.QueryRowContext(ctx, `SELECT official_version_key FROM document_versions WHERE id = ?`,
			citation.VersionID).Scan(&version); err != nil || version != fixture.version {
			t.Fatalf("%s citation version = %q, want %q: %v", fixture.date, version, fixture.version, err)
		}
		if citation.Title != historicalLaw || citation.Article != "2" || citation.SourceURL != fixture.url ||
			citation.Excerpt != fixture.excerpt || citation.StartByte != len(precedingArticle) ||
			citation.EndByte != len(precedingArticle)+len(fixture.excerpt) {
			t.Fatalf("%s incorrect title, source or UTF-8 range: %+v", fixture.date, citation)
		}
		found, err := repository.Find(ctx, current, corpus.Query{
			Keyword: "修订条文召回夹具", ApplicableDate: fixture.date,
		})
		citation.Topic = "m2-fixture"
		if err != nil || len(found) != 1 || found[0] != citation {
			t.Fatalf("%s semantic recall disagrees with API citation: %+v %v", fixture.date, found, err)
		}
		browserHistory = append(browserHistory, browserLookup{Date: fixture.date, Citation: citation})
	}
	transition := call("transition", fmt.Sprintf(
		`{"mode":"source_lookup","statute_name":%q,"article":"第一条"}`, transitionLaw,
	))
	if transition.Status != status.NeedsClarification || len(transition.Citations) != 0 {
		t.Fatalf("unspecified transition rule should require clarification: %+v", transition)
	}
	if found, err := repository.Find(ctx, current, corpus.Query{Keyword: transitionLaw}); err != nil || len(found) != 0 {
		t.Fatalf("semantic/literal lookup accepted a transition rule: %+v %v", found, err)
	}
	for _, region := range []struct{ code, title string }{
		{code: "CN-11", title: "验收样例地区甲规定"},
		{code: "CN-31", title: "验收样例地区乙规定"},
	} {
		record, _, _ := bytes.Cut(history, []byte("\n"))
		local := strings.NewReplacer(`"CN"`, strconv.Quote(region.code), historicalLaw, region.title).Replace(string(record))
		invalid, err := publisher.Import(ctx, strings.NewReader(local), options, encoder)
		if !errors.Is(err, corpus.ErrInvalidCorpus) || invalid.ReleaseID != 0 || len(invalid.Problems) != 1 ||
			!strings.Contains(invalid.Problems[0].Message, "法域") {
			t.Fatalf("unsupported jurisdiction %s passed intake: %+v %v", region.code, invalid, err)
		}
		result := call("region-"+region.code, fmt.Sprintf(
			`{"mode":"source_lookup","statute_name":%q,"article":"第二条"}`, region.title,
		))
		if result.Status != status.InsufficientEvidence || len(result.Citations) != 0 {
			t.Fatalf("unsupported jurisdiction %s unexpectedly found sources: %+v", region.code, result)
		}
	}
	if os.Getenv("LAWQUERY_BROWSER_PACKAGE") != "" {
		// Independent HTTP and browser callers each get the application's normal request allowance.
		browserServer := httptest.NewServer(controller.New(controller.Dependencies{}, controller.WithConsultations(service)))
		defer browserServer.Close()
		expected, err := json.Marshal(browserHistory)
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(ctx, "node", "testdata/m2-citations.cjs", browserServer.URL+"/workspace", string(expected))
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("browser citation check: %v\n%s", err, output)
		}
		t.Log(string(output))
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

	t.Run("TopicScopedCorpus", func(t *testing.T) {
		const wages = "公司拖欠工资，我可以怎么处理？"
		for _, keyword := range []string{wages, "劳动仲裁申请材料与身份证明", "讨薪被殴打如何报警并申请伤情鉴定"} {
			found, err := repository.Find(ctx, snapshot, corpus.Query{Keyword: keyword})
			if err != nil || len(found) != 0 {
				t.Fatalf("rental-only snapshot leaked into %q: %+v %v", keyword, found, err)
			}
		}
		mixedFile, err := os.ReadFile("../../../data/corpus/mainland.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		mixed, err := publisher.Import(ctx, bytes.NewReader(mixedFile), options, encoder)
		if err != nil {
			t.Fatalf("import mixed snapshot: %+v %v", mixed, err)
		}
		if err := publisher.Activate(ctx, mixed.ReleaseID, report.ReleaseID); err != nil {
			t.Fatal(err)
		}
		active, err := repository.Active(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			query   corpus.Query
			title   string
			article string
		}{
			{query: corpus.Query{Keyword: wages}, title: "中华人民共和国劳动合同法", article: "30"},
			{query: corpus.Query{Keyword: "劳动仲裁申请材料与身份证明"}, title: "劳动人事争议仲裁办案规则", article: "29"},
			{query: corpus.Query{Keyword: "讨薪被殴打如何报警并申请伤情鉴定"}, title: "公安机关办理伤害案件规定", article: "18"},
			{query: corpus.Query{Keyword: "殴打他人的治安处罚", ApplicableDate: "2025-12-31"}, title: "中华人民共和国治安管理处罚法", article: "43"},
			{query: corpus.Query{Keyword: "殴打他人的治安处罚", ApplicableDate: "2026-01-01"}, title: "中华人民共和国治安管理处罚法", article: "51"},
			{query: corpus.Query{Keyword: rentalQuestion}, title: rentalLaw, article: depositArticle},
			{query: corpus.Query{StatuteName: "民法典", Article: "1179"}, title: "中华人民共和国民法典", article: "1179"},
		} {
			found, err := repository.Find(ctx, active, tc.query)
			if err != nil {
				t.Fatal(err)
			}
			matched := false
			for _, cite := range found {
				matched = matched || cite.Title == tc.title && cite.Article == tc.article
				if tc.query.Keyword == wages && (cite.Title == rentalLaw || cite.Title == "中华人民共和国民法典") {
					t.Fatalf("out-of-topic wages candidate: %+v", cite)
				}
			}
			if !matched {
				t.Fatalf("%+v missed %s article %s: %+v", tc.query, tc.title, tc.article, found)
			}
		}
		literal := corpus.New(mysql)
		probe := corpus.Query{Keyword: wages, VectorDiagnostics: &corpus.VectorDiagnostics{MaxDistance: 0}}
		scored, err := repository.Find(ctx, active, probe)
		if err != nil || len(scored) == 0 || scored[0].VectorDistance == nil || *scored[0].VectorDistance != 0 {
			t.Fatalf("missing vector diagnostics: %+v %v", scored, err)
		}
		if _, err := literal.Find(ctx, active, probe); err == nil {
			t.Fatal("vector-only diagnostics silently fell back to literal results")
		}
		phrase := "拖欠劳动报酬"
		found, err := literal.Find(ctx, active, corpus.Query{Keyword: phrase})
		if err != nil || len(found) == 0 {
			t.Fatalf("labor literal fallback: %+v %v", found, err)
		}
		found, err = literal.Find(ctx, active, corpus.Query{Keyword: phrase, Topics: []string{"rental"}})
		if err != nil || len(found) != 0 {
			t.Fatalf("literal fallback ignored topic: %+v %v", found, err)
		}
		if err := publisher.Activate(ctx, report.ReleaseID, mixed.ReleaseID); err != nil {
			t.Fatal(err)
		}
	})
}
