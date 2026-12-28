package corpus

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"LawQuery/internal/dao/vector"
)

func TestHybridRankAndScope(t *testing.T) {
	idx := lexicalIndex{}
	for i, row := range []struct{ topic, text string }{
		{"labor", "劳动争议仲裁不收费。"},
		{"rental", "房屋租赁合同押金及费用。"},
		{"labor", "劳动争议调解程序。"},
	} {
		idx.add(lexicalDoc{ref: vector.Candidate{PassageID: int64(i + 1)}, topic: row.topic}, row.text)
	}
	found := idx.rank("劳动仲裁收费", []string{"labor"})
	if len(found) == 0 || found[0].PassageID != 1 {
		t.Fatalf("wrong rank %+v", found)
	}
	if hits := idx.rank("劳动仲裁收费", []string{"rental"}); len(hits) != 0 {
		t.Fatalf("topic leak %v", hits)
	}
	one, two, three := Citation{ID: "1"}, Citation{ID: "2"}, Citation{ID: "3"}
	hits := fusionPool([]Citation{two, one}, []Citation{three, one})
	if len(hits) != 3 || hits[0].ID != "1" {
		t.Errorf("fusion %v", hits)
	}
}

func TestRelatedRules(t *testing.T) {
	if len(linksFor([]Citation{{DocumentType: DocumentStatute, Excerpt: "劳动仲裁费用、管辖、时效"}})) != 0 {
		t.Fatal("injected unrelated articles")
	}
	links := linksFor([]Citation{{Title: "示例法", Excerpt: "本法第四十七条规定", DocumentType: DocumentStatute}})
	if len(links) != 1 || links[0].article != "47" {
		t.Fatal(links)
	}
}

func TestFusionDoesNotUseLiteralAnswerHeuristics(t *testing.T) {
	docs := []Citation{}
	for _, id := range "abcdefghijkl" {
		docs = append(docs, Citation{ID: string(id), Excerpt: "同义表述"})
	}
	docs[5].Excerpt = "拖欠工资"
	got := topCandidates(fusionPool(docs))
	if len(got) != MaxSearchResults || got[0].ID != "a" || got[5].ID != "f" {
		t.Fatalf("post-filter changed retrieval ranking: %v", got)
	}
}

func TestConcurrentIndexRecall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var slot indexSlot
		const date = "2026-12-28"
		ready := make(chan struct{})
		calls := 0
		load := func(ctx context.Context, release int64, day string) (*lexicalIndex, error) {
			calls++
			<-ready
			idx := &lexicalIndex{release: release, date: day}
			idx.add(lexicalDoc{ref: vector.Candidate{PassageID: 42}}, "labor")
			return idx, nil
		}
		const rounds = 20
		results := make(chan int64, rounds)
		for range rounds {
			go func() {
				idx, err := slot.get(t.Context(), 1, date, load)
				if err == nil && idx != nil {
					hits := idx.rank("labor", nil)
					if len(hits) == 1 {
						results <- hits[0].PassageID
						return
					}
				}
				results <- 0
			}()
		}
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := slot.get(ctx, 1, date, load); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled waiter: %v", err)
		}
		close(ready)
		missing := 0
		for range rounds {
			if <-results != 42 {
				missing++
			}
		}
		if missing != 0 || calls != 1 {
			t.Fatalf("missing=%d/%d builds=%d", missing, rounds, calls)
		}
	})
}

func TestIndexWaiterRetriesCanceledBuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var slot indexSlot
		ctx, cancel := context.WithCancel(t.Context())
		load := func(ctx context.Context, release int64, date string) (*lexicalIndex, error) {
			if ctx.Done() != nil {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return &lexicalIndex{release: release, date: date}, nil
		}
		go func() {
			if _, err := slot.get(ctx, 1, "a", load); !errors.Is(err, context.Canceled) {
				t.Errorf("builder: %v", err)
			}
		}()
		synctest.Wait()
		for _, key := range []struct {
			release int64
			date    string
		}{{1, "a"}, {1, "b"}, {2, "a"}} {
			go func() {
				idx, err := slot.get(context.Background(), key.release, key.date, load)
				if err != nil || idx == nil || idx.release != key.release || idx.date != key.date {
					t.Errorf("key=%v index=%v err=%v", key, idx, err)
				}
			}()
		}
		synctest.Wait()
		cancel()
	})
}
