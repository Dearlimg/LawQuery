package corpus

import (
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
	if len(linksFor([]Citation{{DocumentType: DocumentStatute, Excerpt: "劳动仲裁费用、管辖、时效"}})) != 0 {
		t.Fatal("injected unrelated articles")
	}
	links := linksFor([]Citation{{Title: "示例法", Excerpt: "本法第四十七条规定", DocumentType: DocumentStatute}})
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
