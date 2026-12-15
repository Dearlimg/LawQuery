package corpus

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

const reviewedLine = `{"type":"statute","key":"fixture","version":"v1","title":"合成法规","url":"https://www.gov.cn/fixture","authority":"合成机关","jurisdiction":"CN","topic":"rental","published_on":"2020-01-01","valid_from":"2020-02-01","aliases":["合成法"],"body":"第一条 中文原文。\n第二条 第二段。\n继续正文。"}`

func TestImportPreservesArticleByteOffsets(t *testing.T) {
	docs, report, err := parseBatch(strings.NewReader(reviewedLine), "2026-12-10")
	if err != nil || len(docs) != 1 || report.Passages != 2 {
		t.Fatalf("unexpected report: %+v, %v", report, err)
	}
	passage := docs[0].Passages[1]
	if passage.Article != "2" || docs[0].Body[passage.Start:passage.End] != "第二条 第二段。\n继续正文。" {
		t.Fatalf("lost article text or byte offsets: %+v", passage)
	}
}

func TestImportReportsInvalidSourcesAndDuplicateVersions(t *testing.T) {
	invalid := strings.Replace(reviewedLine, "https://www.gov.cn/fixture", "", 1)
	_, report, err := parseBatch(strings.NewReader(invalid+"\n"+reviewedLine+"\n"+reviewedLine), "2026-12-10")
	if err == nil || len(report.Problems) != 2 || report.Problems[0].Line != 1 || report.Problems[1].Line != 3 {
		t.Fatalf("unexpected validation response: %+v, %v", report, err)
	}
}

func TestExtensionArticles(t *testing.T) {
	f, err := os.Open("../../../data/corpus/candidates/extension-2026-12-15.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	docs, report, err := parseBatch(f, "2026-12-15")
	want := map[string]int{
		"cn-public-security-administration-punishments": 144, "cn-work-injury-insurance": 67,
		"cn-domestic-violence-law": 38, "cn-labor-inspection-regulation": 36,
		"cn-labor-dispute-interpretation-1": 54, "cn-labor-dispute-interpretation-2": 21,
	}
	if err != nil || len(docs) != len(want) || report.Passages != 359 {
		t.Fatalf("%+v %v", report, err)
	}
	for _, doc := range docs {
		last := want[doc.Key]
		pos := 0
		for a := 1; a <= last; a++ {
			// Interpretation II art. 21 repealed the first paragraph. No partial article in this batch.
			if doc.Key == "cn-labor-dispute-interpretation-1" && a == 32 {
				continue
			}
			if pos >= len(doc.Passages) || doc.Passages[pos].Article != strconv.Itoa(a) {
				t.Fatalf("%s missing %d", doc.Key, a)
			}
			pos++
		}
		if pos == 0 || pos != len(doc.Passages) {
			t.Fatalf("unexpected articles for %s", doc.Key)
		}
		delete(want, doc.Key)
	}
}
