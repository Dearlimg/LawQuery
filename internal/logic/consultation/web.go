package consultation

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"LawQuery/internal/logic/agent"
	"LawQuery/pkg/officialweb"
)

const (
	maxWebCalls  = 4
	maxPageCalls = 5
	pageRunes    = 1400
	maxWebQuery  = 120
	openPage     = "open_page"
)

type webClient interface {
	Configured() bool
	Search(context.Context, string, string) ([]officialweb.Reference, error)
	SearchPolicy(context.Context, string) ([]officialweb.Reference, error)
	SearchCourt(context.Context, string) ([]officialweb.Reference, error)
	Read(context.Context, string) (officialweb.Reference, error)
}

type webSession struct {
	web                 webClient
	webCalls, pageCalls int
	searches            map[string][]officialweb.Reference
	pages               []officialweb.Reference
	anchors             map[string]string
	opened              map[string]officialweb.Reference
}

func (s *runState) webTools() []agent.Tool {
	fields := schema{"query": textParam("自行拟定的公开检索词，去除个人或单位私密信息", maxWebQuery)}
	desc := webDescription
	if s.web.Configured() {
		fields["source"] = choice("默认官方站点，也可选最高法或中国政府网政策库", "official", "court", "policy")
	} else {
		fields["source"] = choice("默认最高法站内，政策文件可选中国政府网政策库", "court", "policy")
		desc += " 站内搜索适合简短词组。"
	}
	read := object(schema{
		"id":     textParam("本轮检索返回的网页编号", 20),
		"offset": schema{"type": "integer", "minimum": 0, "maximum": 50000, "description": "续读时传 next_offset"},
		"find":   textParam("可选，定位页面中包含此短语的段落", 80),
	}, "id")
	return []agent.Tool{
		{Definition: definition("web_search", desc, object(fields, "query")), Run: s.webSearch, Replayable: true},
		{Definition: definition(openPage, "按候选编号阅读官网正文。返回的片段 id 可填 web_ids。", read), Run: s.readPage, OnSuccess: s.markPage},
	}
}

func (s *runState) webFailure(msg string) (json.RawMessage, error) {
	s.describe(msg)
	return json.Marshal(map[string]any{
		"status": "unavailable", "hint": msg, "searches_left": maxWebCalls - s.webCalls, "reads_left": maxPageCalls - s.pageCalls,
	})
}

func (s *runState) network(sent bool) {
	if step := s.currentActivity(); step != nil {
		step.Network = &sent
	}
}

func safeQuery(q string) bool {
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || strings.ContainsRune("()-—.（）", r) {
			return -1
		}
		return r
	}, q)
	return validText(q, maxWebQuery) && redact(q) == q && redact(compact) == compact &&
		!strings.Contains(q, "[已隐去]") && !strings.ContainsAny(q, "@/\\\r\n") && strings.IndexFunc(q, unicode.IsControl) < 0
}

func (s *runState) webSearch(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	s.network(false)
	if s.web == nil {
		return s.webFailure("联网未启用")
	}
	var in struct{ Query, Source string }
	if json.Unmarshal(args, &in) != nil || !safeQuery(strings.TrimSpace(in.Query)) {
		return nil, invalidParam("query", "只传去除联系方式、个人标识、网址的简短公开查询词。")
	}
	q := strings.Join(strings.Fields(in.Query), " ")
	court := in.Source == "court" || !s.web.Configured()
	source := "官方站点"
	if in.Source == "policy" {
		source = "中国政府网政策库"
	} else if court {
		source = "最高人民法院站内"
	}
	key := source + " " + q
	refs, cached := s.searches[key]
	if !cached {
		if s.webCalls >= maxWebCalls {
			return s.webFailure("本轮搜索次数已用完，仍可阅读已有网页。")
		}
		s.webCalls++
		s.network(true)
		if s.emit != nil && s.emit.Enabled() {
			s.emit.Status("web_search", "正在检索"+source, StateRunning)
		}
		var err error
		if in.Source == "policy" {
			refs, err = s.web.SearchPolicy(ctx, q)
		} else if court {
			refs, err = s.web.SearchCourt(ctx, q)
		} else {
			refs, err = s.web.Search(ctx, q, "")
		}
		outcome := "ok"
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			outcome = "timeout"
		case errors.Is(err, officialweb.ErrNoPage), err == nil && len(refs) == 0:
			outcome = "no_page"
		case err != nil:
			outcome = "provider_error"
		}
		if a := s.audit; a != nil && a.logger != nil {
			a.logger.Info("consultation web", "run_id", a.runID, "attempt", s.webCalls, "outcome", outcome, "result_count", len(refs))
		}
		if outcome == "timeout" {
			return s.webFailure("联网查询超时")
		}
		if outcome == "provider_error" {
			return s.webFailure(source + "暂不可用")
		}
		if s.searches == nil {
			s.searches = make(map[string][]officialweb.Reference)
		}
		s.searches[key] = refs
	}
	if step := s.currentActivity(); step != nil {
		step.Scope = source
	}
	matches := []pageHit{}
	for _, ref := range refs {
		matches = append(matches, s.addPage(ref))
	}
	if len(matches) == 0 {
		return s.webFailure(source + "未找到匹配结果，可调整检索词。")
	}
	if cached {
		s.describe("复用本轮检索结果")
	}
	return json.Marshal(map[string]any{
		"source": source, "pages": matches, "cached": cached,
		"searches_left": maxWebCalls - s.webCalls, "reads_left": maxPageCalls - s.pageCalls,
	})
}

type pageHit struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Host  string `json:"host"`
	New   bool   `json:"new"`
}

func (s *runState) addPage(ref officialweb.Reference) pageHit {
	ref.Title = redact(ref.Title)
	ref.Excerpt = ""
	isNew := true
	for _, prev := range s.pages {
		if prev.URL == ref.URL {
			ref.ID = prev.ID
			isNew = false
			break
		}
	}
	if isNew {
		ref.ID = "w" + strconv.Itoa(len(s.pages)+1)
		s.pages = append(s.pages, ref)
	}
	if step := s.currentActivity(); step != nil {
		step.Links = append(step.Links, PublicLink{Title: ref.Title, URL: ref.URL})
	}
	hit := pageHit{ID: ref.ID, Title: ref.Title, New: isNew}
	if u, err := url.Parse(ref.URL); err == nil {
		hit.Host = u.Hostname()
	}
	return hit
}

type pagePart struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Excerpt   string `json:"excerpt"`
	Next      int    `json:"next_offset,omitempty"`
	ReadsLeft int    `json:"reads_left"`
}

func (s *runState) page(id string) *officialweb.Reference {
	for i := range s.pages {
		if s.pages[i].ID == id {
			return &s.pages[i]
		}
	}
	return nil
}

func (s *runState) readPage(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	s.network(false)
	var in struct {
		ID, Find string
		Offset   int
	}
	if json.Unmarshal(args, &in) != nil || in.Offset < 0 {
		return nil, invalidParam("id", "请使用检索结果中的网页编号")
	}
	id := in.ID
	if _, ok := s.opened[id]; ok {
		base, suffix, _ := strings.Cut(id, ".")
		if suffix != "" && in.Offset == 0 {
			in.Offset, _ = strconv.Atoi(suffix)
		}
		id = base
	}
	page := s.page(id)
	if page == nil {
		return nil, invalidParam("id", "只能打开本轮已返回的网页编号，不能传网址。")
	}
	if page.Excerpt == "" {
		if s.pageCalls >= maxPageCalls {
			return s.webFailure("本轮打开网页次数已用完")
		}
		s.pageCalls++
		s.network(true)
		ref, err := s.web.Read(ctx, page.URL)
		if err != nil || ref.Excerpt == "" {
			return s.webFailure("未能读取官网正文，不能据标题推断内容。")
		}
		page.Excerpt = redact(ref.Excerpt)
		page.Checked = ref.Checked
		if ref.Title != "" {
			page.Title = redact(ref.Title)
		}
	}
	text := []rune(page.Excerpt)
	start := in.Offset
	if anchor := s.anchors[id]; anchor != "" && in.Offset == 0 && in.Find == "" {
		if pos := strings.LastIndex(page.Excerpt, anchor); pos >= 0 {
			start = max(0, utf8.RuneCountInString(page.Excerpt[:pos])-60)
		}
	}
	if in.Find != "" {
		pos := strings.LastIndex(page.Excerpt, in.Find)
		if pos < 0 {
			return s.webFailure("正文未定位到该短语，可省略 find 从头阅读。")
		}
		start = max(0, utf8.RuneCountInString(page.Excerpt[:pos])-60)
	}
	if start >= len(text) {
		return s.webFailure("已到正文末尾")
	}
	end := min(start+pageRunes, len(text))
	out := pagePart{ID: id, Title: page.Title, Excerpt: string(text[start:end]), ReadsLeft: maxPageCalls - s.pageCalls}
	if start > 0 {
		out.ID += "." + strconv.Itoa(start)
	}
	if end < len(text) {
		out.Next = end
	}
	if step := s.currentActivity(); step != nil {
		step.Links = []PublicLink{{Title: page.Title, URL: page.URL}}
	}
	s.describe("已读取 " + strconv.Itoa(end-start) + " 字")
	return json.Marshal(out)
}

// Only mark an excerpt when the runner actually delivers it to the model.
func (s *runState) markPage(data json.RawMessage) {
	var part pagePart
	if json.Unmarshal(data, &part) != nil || part.Excerpt == "" {
		return
	}
	id, _, _ := strings.Cut(part.ID, ".")
	page := s.page(id)
	if page == nil || !strings.Contains(page.Excerpt, part.Excerpt) {
		return
	}
	if s.opened == nil {
		s.opened = make(map[string]officialweb.Reference)
	}
	ref := *page
	ref.ID, ref.Excerpt = part.ID, part.Excerpt
	s.opened[ref.ID] = ref
}

func (s *runState) citedPages(items []Issue) []officialweb.Reference {
	refs := []officialweb.Reference{}
	seen := map[string]bool{}
	for _, item := range items {
		for _, id := range item.WebIDs {
			if ref, ok := s.opened[id]; ok && !seen[id] {
				refs = append(refs, ref)
				seen[id] = true
			}
		}
	}
	return refs
}
