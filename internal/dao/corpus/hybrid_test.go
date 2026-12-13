package corpus

import (
	"reflect"
	"testing"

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
	hits := fuse("仲裁", []Citation{two, one}, []Citation{three, one})
	if len(hits) != 3 || hits[0].ID != "1" {
		t.Errorf("fusion %v", hits)
	}
}

func TestRelatedRules(t *testing.T) {
	cases := map[string][]string{"管辖": {"13", "21"}, "不服终局裁决": {"47", "48", "49", "50"}, "劳动仲裁费用": {"53"}, "劳动仲裁多久": {"43"}}
	for q, want := range cases {
		var got []string
		for _, r := range linksFor(Query{Keyword: q, Topics: []string{"labor"}}, nil) {
			got = append(got, r.article)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v", q, got)
		}
	}
	links := linksFor(Query{}, []Citation{{Title: "示例法", Excerpt: "本法第四十七条规定", DocumentType: DocumentStatute}})
	if len(links) != 1 || links[0].article != "47" {
		t.Fatal(links)
	}
}

func TestAdaptiveResults(t *testing.T) {
	docs := []Citation{}
	for _, id := range "abcdefghijkl" {
		docs = append(docs, Citation{ID: string(id), Excerpt: "其他内容"})
	}
	if got := len(fuse("拖欠工资", docs)); got != baseResults {
		t.Fatalf("weak tail retained: %d", got)
	}
	for i := range 7 {
		docs[i].Excerpt = "拖欠劳动者工资"
	}
	if got := len(fuse("拖欠工资", docs)); got != 7 {
		t.Fatalf("lost relevant matches: %d", got)
	}
	if got := len(fuse("拖欠工资", docs, docs)); got != MaxSearchResults {
		t.Fatalf("cross-lane cap: %d", got)
	}
}
