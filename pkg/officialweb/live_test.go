package officialweb

import (
	"os"
	"testing"
)

func TestOfficialPagesLive(t *testing.T) {
	q := os.Getenv("LAWQUERY_WEB_LIVE_QUERY")
	if q == "" {
		t.Skip("explicit live query required")
	}
	c := New("")
	var refs []Reference
	var err error
	if os.Getenv("LAWQUERY_WEB_LIVE_SOURCE") == "policy" {
		refs, err = c.SearchPolicy(t.Context(), q)
	} else {
		refs, err = c.SearchCourt(t.Context(), q)
	}
	if err != nil {
		t.Fatal(err)
	}
	article, err := c.Read(t.Context(), refs[0].URL)
	if err != nil || article.Excerpt == "" {
		t.Fatal(err)
	}
	t.Log(article.Title, len([]rune(article.Excerpt)))
}
