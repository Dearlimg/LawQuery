package corpus

import (
	"context"
	"crypto/sha256"
	"testing"
)

func TestFindRejectsUnverifiedDateBeforeQuery(t *testing.T) {
	repo := New(nil)
	snapshot := Snapshot{ID: "1", VerifiedOn: "2026-01-31"}
	query := Query{StatuteName: "规范样本", Article: "第一条", ApplicableDate: "2026-02-01"}
	got, err := repo.Find(context.Background(), snapshot, query)
	if err != nil || len(got) != 0 {
		t.Fatalf("Find() = %v, %v; want no results for an unverified date", got, err)
	}
}

func TestArticleKey(t *testing.T) {
	for input, want := range map[string]string{
		"第 四十七 条":  "47",
		"第４７條":     "47",
		"047":      "47",
		"第一千二百六十条": "1260",
		"第一千零一十条":  "1010",
		"第四十七条之一":  "47-1",
		"47-1":     "47-1",
		"第四十七条第一款": "",
		"第一百二条":    "",
		"第零条":      "",
	} {
		if got := articleKey(input); got != want {
			t.Errorf("articleKey(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestAliasKey(t *testing.T) {
	if got := aliasKey(" 《 劳动合同法 Ｖ２ 》 "); got != "劳动合同法v2" {
		t.Fatalf("aliasKey() = %q", got)
	}
}

func TestVerifiedExcerptPreservesUTF8Bytes(t *testing.T) {
	body := []byte("略甲🙂乙\n字")
	start, end := len("略"), len("略甲🙂乙\n")
	excerpt := body[start:end]
	digest := sha256.Sum256(excerpt)
	if !verifiedExcerpt(start, end, excerpt, digest[:]) {
		t.Fatalf("rejected matching UTF-8 excerpt %q", excerpt)
	}
	if verifiedExcerpt(start, end+1, excerpt, digest[:]) {
		t.Error("accepted shortened range")
	}
	if verifiedExcerpt(start, end, []byte("甲🙂丙\n"), digest[:]) {
		t.Error("accepted text with a mismatched digest")
	}
	brokenRune := body[start+1 : end]
	brokenDigest := sha256.Sum256(brokenRune)
	if verifiedExcerpt(start+1, end, brokenRune, brokenDigest[:]) {
		t.Error("accepted range starting inside a UTF-8 code point")
	}
}

func TestPublicSourceURL(t *testing.T) {
	for input, want := range map[string]bool{
		"https://flk.npc.gov.cn/doc?x=1#article": true,
		"http://www.gov.cn/path":                 true,
		"//www.gov.cn/path":                      false,
		"javascript:alert(1)":                    false,
		"https://www.gov.cn@host.internal/path":  false,
		"https://localhost/path":                 false,
		"http://127.0.0.1/path":                  false,
		"http://0x7f.0.0.0x1/path":               false,
		"https://corp.internal/path":             false,
		"https://[::1]/path":                     false,
		"https://www.gov.cn:99999/path":          false,
	} {
		if got := publicSourceURL(input); got != want {
			t.Errorf("publicSourceURL(%q) = %t, want %t", input, got, want)
		}
	}
}
