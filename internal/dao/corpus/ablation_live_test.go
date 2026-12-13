//go:build live

package corpus

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"math"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"LawQuery/internal/config"
	"LawQuery/internal/dao/vector"
	"LawQuery/pkg/embedding"
	_ "github.com/jackc/pgx/v5/stdlib"
)

type probe struct {
	ID                   int
	Question, On, Target string
	Evidence             []string
}

type metrics struct {
	n, first, three, five, ten, complete, multi, allMulti int
	reciprocal, ndcg, r5, r10                             float64
	elapsed                                               []time.Duration
}

func (m *metrics) add(gold []string, hits []Citation, versions map[string]string, d time.Duration) int {
	m.n++
	m.elapsed = append(m.elapsed, d)
	rank, count, at5 := 0, 0, 0
	dcg, ideal := 0., 0.
	seen := map[string]bool{}
	for i := range min(len(gold), MaxSearchResults) {
		ideal += 1 / math.Log2(float64(i+2))
	}
	for i, c := range hits {
		key := versions[c.VersionID] + "#" + c.Article
		if seen[key] || !slices.Contains(gold, key) {
			continue
		}
		seen[key] = true
		count++
		if i < 5 {
			at5++
		}
		dcg += 1 / math.Log2(float64(i+2))
		if rank == 0 {
			rank = i + 1
		}
	}
	m.ndcg += dcg / ideal
	m.r5 += float64(at5) / float64(len(gold))
	m.r10 += float64(count) / float64(len(gold))
	if len(gold) > 1 {
		m.multi++
		if count == len(gold) {
			m.allMulti++
		}
	}
	if count == len(gold) {
		m.complete++
	}
	if rank > 0 {
		m.reciprocal += 1 / float64(rank)
		m.ten++
		if rank <= 5 {
			m.five++
		}
		if rank <= 3 {
			m.three++
		}
		if rank == 1 {
			m.first++
		}
	}
	return rank
}

func (m *metrics) report(t *testing.T, name string) {
	slices.Sort(m.elapsed)
	n := float64(m.n)
	t.Logf("%s n=%d hits@1/3/5/10=%d/%d/%d/%d recall@5/10=%.4f/%.4f mrr=%.4f ndcg=%.4f complete=%d multi=%d/%d p95=%v",
		name, m.n, m.first, m.three, m.five, m.ten, m.r5/n, m.r10/n, m.reciprocal/n, m.ndcg/n,
		m.complete, m.allMulti, m.multi, m.elapsed[int(math.Ceil(.95*n))-1])
}

func TestAblationMetrics(t *testing.T) {
	var m metrics
	versions := map[string]string{"1": "law@v1", "2": "law@v2"}
	gold := []string{"law@v1#1", "law@v1#2"}
	hits := []Citation{{VersionID: "2", Article: "1"}, {VersionID: "1", Article: "1"}, {VersionID: "1", Article: "1"}}
	rank := m.add(gold, hits, versions, time.Second)
	if rank != 2 || m.r5 != 0.5 || m.r10 != 0.5 || m.reciprocal != 0.5 || m.complete != 0 || m.allMulti != 0 {
		t.Fatal("version or duplicate counted", m)
	}
	hits = append(hits, Citation{}, Citation{}, Citation{VersionID: "1", Article: "2"})
	m.add(gold, hits, versions, time.Second)
	if m.r5 != 1 || m.r10 != 1.5 || m.allMulti != 1 || m.multi != 2 || m.complete != 1 {
		t.Fatal(m)
	}
}

// Compare identical verified candidates. No answer generation or database writes.
func TestLiveAblation(t *testing.T) {
	path := os.Getenv("LAWQUERY_ABLATION")
	if path == "" {
		t.Skip("set LAWQUERY_ABLATION to a labeled JSONL file")
	}
	cfg, err := config.LoadDatabases()
	if err != nil {
		t.Fatal(err)
	}
	my, err := sql.Open("mysql", cfg.MySQLDSN(false))
	if err != nil {
		t.Fatal("mysql config")
	}
	defer my.Close()
	pg, err := sql.Open("pgx", cfg.PostgresURL())
	if err != nil {
		t.Fatal("pg config")
	}
	defer pg.Close()
	profile, key, timeout, err := config.LoadEmbedding()
	if err != nil {
		t.Fatal(err)
	}
	ranker, err := config.LoadReranker()
	if err != nil || ranker == nil {
		t.Fatal("enable reranker", err)
	}
	r := NewWithSemantic(my, pg, embedding.New(profile, key, timeout), profile)
	ctx := t.Context()
	snap, err := r.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id, err := strconv.ParseInt(snap.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := my.QueryContext(ctx, `SELECT d.document_version_id,concat(s.source_key,'@',d.official_version_key)
 FROM release_documents d JOIN source_documents s ON d.source_document_id=s.id WHERE d.release_id=?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	versions := map[string]string{}
	for rows.Next() {
		var version, label string
		if err := rows.Scan(&version, &label); err != nil {
			t.Fatal(err)
		}
		versions[version] = label
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	t.Log("snapshot", id, snap.VerifiedOn, profile.Model)
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	sc := bufio.NewScanner(file)
	names := []string{"bm25", "dense", "baseline", "rrf10", "rerank"}
	stats := make([]metrics, len(names))
	skipped, fallback := 0, 0
	warmed := map[string]bool{}
	for sc.Scan() {
		var p probe
		if err := json.Unmarshal(sc.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		if p.Target != "" {
			p.Evidence = []string{p.Target}
		}
		if len(p.Evidence) == 0 {
			skipped++
			continue
		}
		if p.On == "" || p.On > snap.VerifiedOn {
			t.Fatal("invalid date", p.ID)
		}
		q := Query{Keyword: p.Question, ApplicableDate: p.On}
		if !warmed[p.On] {
			if _, err := r.lexicalFind(ctx, snap, id, p.On, Query{}); err != nil {
				t.Fatal(err)
			}
			warmed[p.On] = true
		}
		start := time.Now()
		dense, err := r.vectorFind(ctx, snap, id, p.On, p.Question, vector.SearchOptions{MaxDistance: vector.DefaultMaxCosineDistance}, false)
		if err != nil {
			t.Fatal("dense failed", p.ID, err)
		}
		denseTime := time.Since(start)
		start = time.Now()
		lex, err := r.lexicalFind(ctx, snap, id, p.On, q)
		if err != nil {
			t.Fatal(err)
		}
		lexTime := time.Since(start)
		start = time.Now()
		pool, lanes := fusionPool(p.Question, dense, lex)
		fusionTime := time.Since(start)
		base := adaptive(p.Question, pool, lanes)
		baseTime := time.Since(start)
		start = time.Now()
		ranked := base
		if len(pool) > 1 {
			ranked, err = rerankPool(ctx, ranker, p.Question, pool)
			if err != nil {
				fallback++
				t.Log("fallback", p.ID, err)
				ranked = base
				if fallback >= 3 && fallback == stats[0].n+1 {
					t.Fatal("reranker unavailable")
				}
			}
		}
		extra := time.Since(start)
		both := lexTime + denseTime
		times := []time.Duration{lexTime, denseTime, both + baseTime, both + fusionTime, both + fusionTime + extra}
		ranks := []int{}
		for i, hits := range [][]Citation{lex, dense, base, pool[:min(len(pool), MaxSearchResults)], ranked} {
			start = time.Now()
			final := r.withRelated(ctx, snap, q, hits)
			ranks = append(ranks, stats[i].add(p.Evidence, final, versions, times[i]+time.Since(start)))
		}
		t.Logf("id=%d ranks=%v pool=%d extra=%v", p.ID, ranks, len(pool), extra)
	}
	if sc.Err() != nil {
		t.Fatal(sc.Err())
	}
	if stats[0].n == 0 || stats[0].ten+stats[1].ten == 0 {
		t.Fatal("no matched labels")
	}
	for i, name := range names {
		stats[i].report(t, name)
	}
	t.Log("skipped", skipped, "fallback", fallback)
}
