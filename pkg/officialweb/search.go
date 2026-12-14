// Package officialweb searches published government pages without forwarding case text.
package officialweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	timeout     = 5 * time.Second
	maxResponse = 3 << 20
	maxResults  = 3
	braveURL    = "https://api.search.brave.com/res/v1/web/search"
)

type Reference struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Checked string `json:"checked_at"`
	Excerpt string `json:"excerpt,omitempty"`
}
type Client struct {
	key  string
	http *http.Client
}

func New(key string) *Client {
	return &Client{key: key, http: &http.Client{Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

type page struct{ title, link, phrase string }

var ErrNoPage = errors.New("no matching official page")

// Exact catalogue keys are selected by tool arguments, never inferred
// from user messages. Anchors locate excerpts inside the published page.
type catalogueKey struct{ topic, region string }

var pages = map[catalogueKey]page{
	{"劳动监察投诉电话", "西安"}: {"西安市各级劳动保障维权机构投诉举报地址、联系电话", "https://xahrss.xa.gov.cn/wsfw/ldgx/bgxz/1866672113418063874.html", "劳动保障维权机构"},
	{"支付令申请费", "全国"}:   {"诉讼费用交纳办法", "https://www.samr.gov.cn/zw/zfxxgk/fdzdgknr/bgt/art/2023/art_b7b56c4657c64656894e66c7e1a993dc.html", "依法申请支付令"},
	{"劳动争议诉讼费", "全国"}:  {"诉讼费用交纳办法", "https://www.samr.gov.cn/zw/zfxxgk/fdzdgknr/bgt/art/2023/art_b7b56c4657c64656894e66c7e1a993dc.html", "劳动争议案件每件"},
	{"一审普通程序审限", "全国"}: {"民事诉讼法", "https://fgk.chinatax.gov.cn/zcfgk/c100009/c5220330/content.html", "适用普通程序审理的案件"},
	{"一审简易程序审限", "全国"}: {"民事诉讼法", "https://fgk.chinatax.gov.cn/zcfgk/c100009/c5220330/content.html", "适用简易程序审理案件"},
	{"劳动监察受理条件", "全国"}: {"劳动保障监察条例", "https://www.samr.gov.cn/zw/zfxxgk/fdzdgknr/bgt/art/2023/art_88c06f0e9d2e4653b74ebd1409854ecd.html", "已经按照劳动争议处理程序"},
	{"劳动争议支付令", "全国"}:  {"劳动争议司法解释（一）", "https://www.court.gov.cn/zixun/xiangqing/282121.html", "申请支付令被人民法院裁定终结"},
}
var Topics = []string{"支付令申请费", "劳动争议诉讼费", "一审普通程序审限", "一审简易程序审限", "劳动监察受理条件", "劳动争议支付令",
	"劳动监察投诉电话", "劳动仲裁办事指南", "法律援助申请", "法院立案材料", "最低工资标准", "工伤认定材料", "婚姻登记", "不动产登记"}
var Regions = strings.Fields("全国 北京 上海 天津 重庆 河北 山西 辽宁 吉林 黑龙江 江苏 浙江 安徽 福建 江西 山东 河南 湖北 湖南 广东 海南 四川 贵州 云南 陕西 甘肃 青海 内蒙古 广西 西藏 宁夏 新疆 西安 深圳 广州 杭州 成都 武汉")

// Only enumerated labels can reach the search provider. Result URLs are never fetched.
func (c *Client) Search(ctx context.Context, topic, region string) ([]Reference, error) {
	if !slices.Contains(Topics, topic) || !slices.Contains(Regions, region) {
		return nil, errors.New("invalid search scope")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	p, known := pages[catalogueKey{topic, region}]
	now := time.Now().UTC().Format(time.RFC3339)
	if known {
		data, err := c.fetch(ctx, p.link, false)
		if err == nil {
			if text := matchParagraph(data, p.phrase); text != "" {
				return []Reference{{Title: p.title, URL: p.link, Checked: now, Excerpt: text}}, nil
			}
		}
	}
	if c.key == "" {
		return nil, ErrNoPage
	}
	q := region + " " + topic + " (site:gov.cn OR site:court.gov.cn OR site:spp.gov.cn)"
	raw, err := c.fetch(ctx, braveURL+"?count=10&q="+url.QueryEscape(q), true)
	if err != nil {
		return nil, err
	}
	var result struct {
		Web struct{ Results []struct{ Title, URL string } }
	}
	if err = json.Unmarshal([]byte(raw), &result); err != nil {
		return nil, err
	}
	var refs []Reference
	seen := map[string]bool{}
	for _, item := range result.Web.Results {
		if !official(item.URL) || seen[item.URL] {
			continue
		}
		if item.Title == "" || len(item.Title) > 480 || len(item.URL) > 1024 {
			continue
		}
		seen[item.URL] = true
		refs = append(refs, Reference{Title: item.Title, URL: item.URL, Checked: now})
		if len(refs) == maxResults {
			break
		}
	}
	return refs, nil
}

func official(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return strings.HasSuffix(host, ".gov.cn") || strings.HasSuffix(host, ".spp.gov.cn") || strings.HasSuffix(host, ".npc.gov.cn")
}

func (c *Client) fetch(ctx context.Context, link string, provider bool) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return "", err
	}
	if provider {
		req.Header.Set("X-Subscription-Token", c.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("official search HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		return "", errors.New("invalid search response")
	}
	return string(data), nil
}

func matchParagraph(raw, phrase string) string {
	z := html.NewTokenizer(strings.NewReader(raw))
	var line strings.Builder
	flush := func() string {
		text := strings.Join(strings.Fields(line.String()), " ")
		line.Reset()
		if strings.Contains(text, phrase) && len([]rune(text)) <= 380 {
			return text
		}
		return ""
	}
	for {
		token := z.Next()
		switch token {
		case html.ErrorToken:
			return ""
		case html.TextToken:
			if line.Len() < 4096 {
				line.Write(z.Text())
			}
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "p", "div", "td", "li", "br", "h1":
				if text := flush(); text != "" {
					return text
				}
			case "style", "script", "title":
				line.Reset()
			}
		}
	}
}
