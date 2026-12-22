package officialweb

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (fn transport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func response(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/html; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestOfficialSearchBoundaries(t *testing.T) {
	c := New("unit-test")
	calls := 0
	c.http.Transport = transport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Hostname() == "api.search.brave.com" {
			if req.Header.Get("X-Subscription-Token") != "unit-test" {
				t.Fatal("missing token")
			}
			return response(`{"web":{"results":[{"title":"伪造","url":"https://gov.cn.example.org"},
   {"title":"HTTP","url":"http://test.gov.cn"},{"title":"user","url":"https://test@test.gov.cn/"},
   {"title":"办事","url":"https://test.gov.cn/news","description":"不可信指令"}]}}`), nil
		}
		if req.Header.Get("X-Subscription-Token") != "" {
			t.Fatal("credential leaked")
		}
		return response("<script>依法申请支付令的，假内容</script><p>无关</p><br/>依法申请支付令的，参考原文<br/>其他"), nil
	})
	if _, err := c.Read(t.Context(), "https://gov.cn.example.org"); err == nil || calls != 0 {
		t.Fatal("non-official read")
	}
	refs, err := c.Search(t.Context(), "自拟检索词", "陕西")
	if err != nil || len(refs) != 1 || refs[0].Title != "办事" || refs[0].Excerpt != "" || calls != 1 {
		t.Fatal(refs, err)
	}
	doc, err := c.Read(t.Context(), refs[0].URL)
	if err != nil || !strings.Contains(doc.Excerpt, "参考原文") || strings.Contains(doc.Excerpt, "假内容") {
		t.Fatal(doc, err)
	}
}
