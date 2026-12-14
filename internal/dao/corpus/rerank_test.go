package corpus

import (
	"context"
	"reflect"
	"testing"
)

type rankFunc func(context.Context, string, []string) ([]int, error)

func (f rankFunc) Rank(ctx context.Context, q string, d []string) ([]int, error) { return f(ctx, q, d) }

func TestRerankBeforeTruncation(t *testing.T) {
	docs := []Citation{}
	for _, id := range "abcdefghijkl" {
		docs = append(docs, Citation{ID: string(id), Excerpt: string(id)})
	}
	r := New(nil).WithReranker(rankFunc(func(_ context.Context, q string, d []string) ([]int, error) {
		if len(d) != 12 || q != "问" || d[11] != " \nl" {
			t.Fatal(q, d)
		}
		return []int{11, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, nil
	}))
	got, err := r.rankCandidates(t.Context(), "问", docs, docs[:1])
	if err != nil || len(got) != MaxSearchResults || got[0] != docs[11] {
		t.Fatal(got, err)
	}
}

func TestRerankFallback(t *testing.T) {
	docs := []Citation{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	r := New(nil)
	want := topCandidates(fusionPool(docs))
	for _, ranker := range []Reranker{nil, rankFunc(func(context.Context, string, []string) ([]int, error) {
		return nil, context.DeadlineExceeded
	})} {
		got, err := r.WithReranker(ranker).rankCandidates(t.Context(), "问", docs)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal(got, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.rankCandidates(ctx, "问", docs); err != context.Canceled {
		t.Fatal(err)
	}
}
