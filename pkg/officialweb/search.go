// Package officialweb finds and reads public government sources.
package officialweb

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	maxResults     = 5
	maxURLBytes    = 1024
	maxTitleRunes  = 120
	maxQueryRunes  = 256
	maxRegionRunes = 64
	braveURL       = "https://api.search.brave.com/res/v1/web/search"
	courtSearch    = "https://www.court.gov.cn/search.html"
)

var (
	ErrNoPage        = errors.New("no matching official page")
	ErrNotConfigured = errors.New("official search provider not configured")
	courtDetail      = regexp.MustCompile(`^/[A-Za-z0-9_-]+/xiangqing/[0-9]+\.html$`)
)

type Reference struct {
	ID      string `json:"id,omitempty"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Checked string `json:"checked_at"`
	Excerpt string `json:"excerpt,omitempty"`
}

type Client struct {
	key  string
	http *http.Client
}

func validQuery(query string) bool {
	length := utf8.RuneCountInString(query)
	return length > 0 && length <= maxQueryRunes && strings.IndexFunc(query, unicode.IsControl) < 0
}

type searchHit struct{ Title, URL, Summary string }

// Search receives an anonymized query from the consultation tool. A search
// hit identifies a candidate. Its contents are only available through Read.
func (c *Client) Search(ctx context.Context, query, region string) ([]Reference, error) {
	query, region = strings.TrimSpace(query), strings.TrimSpace(region)
	badRegion := utf8.RuneCountInString(region) > maxRegionRunes || strings.IndexFunc(region, unicode.IsControl) >= 0
	if !validQuery(query) || badRegion {
		return nil, errors.New("invalid search query")
	}
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	q := strings.TrimSpace(region+" "+query) + " site:gov.cn"
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		braveURL+"?count=10&q="+url.QueryEscape(q),
		nil,
	)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Subscription-Token", c.key)
	req.Header.Set("Accept", "application/json")
	raw, _, err := c.fetch(req)
	if err != nil {
		return nil, err
	}
	var result struct {
		Web struct{ Results []searchHit }
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return references(result.Web.Results)
}

// SearchPolicy uses the central government's public policy library. Prioritize
// matches highlighted by the provider in document titles across all categories.
func (c *Client) SearchPolicy(ctx context.Context, query string) ([]Reference, error) {
	if !validQuery(query) {
		return nil, ErrNoPage
	}
	endpoint := "https://sousuo.www.gov.cn/search-gov/data?t=zhengcelibrary&p=0&n=10&q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	data, _, err := c.fetch(req)
	if err != nil {
		return nil, err
	}
	type group struct{ ListVO []searchHit }
	var response struct {
		Code     int
		SearchVO struct{ CatMap map[string]group }
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, err
	}
	if response.Code != http.StatusOK {
		return nil, errors.New("policy search unavailable")
	}
	hits := []searchHit{}
	clean := strings.NewReplacer("<em>", "", "</em>", "", "<br/>", " ")
	score := func(hit searchHit) int {
		return 2*strings.Count(hit.Title, "<em>") + strings.Count(hit.Summary, "<em>")
	}
	for _, name := range slices.Sorted(maps.Keys(response.SearchVO.CatMap)) {
		for _, hit := range response.SearchVO.CatMap[name].ListVO {
			hits = append(hits, hit)
		}
	}
	slices.SortStableFunc(hits, func(a, b searchHit) int { return score(b) - score(a) })
	for i := range hits {
		hits[i].Title = clean.Replace(hits[i].Title)
	}
	return references(hits)
}

// SearchCourt queries the Supreme People's Court's own index. Only article
// links inside the result list qualify, not navigation or related links.
func (c *Client) SearchCourt(ctx context.Context, query string) ([]Reference, error) {
	query = strings.TrimSpace(query)
	if !validQuery(query) {
		return nil, errors.New("invalid search query")
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		courtSearch+"?content="+url.QueryEscape(query),
		nil,
	)
	if err != nil {
		return nil, err
	}
	doc, err := c.document(req)
	if err != nil {
		return nil, err
	}
	hits := make([]searchHit, 0, maxResults)
	for node := range doc.Descendants() {
		if !slices.Contains(strings.Fields(attr(node, "class")), "search_list") {
			continue
		}
		for a := range node.Descendants() {
			if a.Type != html.ElementNode || a.Data != "a" {
				continue
			}
			link, err := req.URL.Parse(attr(a, "href"))
			if err != nil || link.Host != req.URL.Host || !courtDetail.MatchString(link.Path) {
				continue
			}
			title := attr(a, "title")
			if title == "" {
				title = visibleText(a)
			}
			hits = append(hits, searchHit{Title: title, URL: link.String()})
		}
		break
	}
	return references(hits)
}

func references(hits []searchHit) ([]Reference, error) {
	refs := make([]Reference, 0, maxResults)
	now := time.Now().UTC().Format(time.RFC3339)
	seen := map[string]bool{}
	for _, item := range hits {
		link, _, _ := strings.Cut(item.URL, "#")
		if !official(link) || seen[link] {
			continue
		}
		title := normalizedText(html.UnescapeString(item.Title), maxTitleRunes)
		if title == "" {
			continue
		}
		seen[link] = true
		refs = append(refs, Reference{Title: title, URL: link, Checked: now})
		if len(refs) == maxResults {
			break
		}
	}
	if len(refs) == 0 {
		return nil, ErrNoPage
	}
	return refs, nil
}

func official(raw string) bool {
	if len(raw) > maxURLBytes || strings.ContainsAny(raw, "\\ \t\r\n") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return false
	}
	if u.User != nil || u.Host != u.Hostname() {
		return false
	}
	host := strings.ToLower(u.Host)
	if !strings.HasSuffix(host, ".gov.cn") || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if r != '-' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
				return false
			}
		}
	}
	return true
}
