package officialweb

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const maxPageRunes = 50000

func (c *Client) document(req *http.Request) (*html.Node, error) {
	raw, contentType, err := c.fetch(req)
	if err != nil {
		return nil, err
	}
	if contentType == "" {
		contentType = http.DetectContentType(raw)
	}
	if !strings.Contains(strings.ToLower(contentType), "html") {
		return nil, ErrNoPage
	}
	reader, err := charset.NewReader(bytes.NewReader(raw), contentType)
	if err != nil {
		return nil, err
	}
	return html.Parse(io.LimitReader(reader, maxResponse))
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
func normalizedText(s string, limit int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	return string(r[:min(limit, len(r))])
}

func visibleText(n *html.Node) string {
	var b strings.Builder
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		if node.Type == html.TextNode {
			b.WriteString(node.Data)
			b.WriteByte(' ')
			return
		}
		if node.Type == html.ElementNode {
			switch node.Data {
			case "script", "style", "template", "noscript", "iframe", "nav", "header", "footer", "form", "aside", "svg":
				return
			}
			for _, a := range node.Attr {
				if a.Key == "hidden" || a.Key == "aria-hidden" && a.Val == "true" {
					return
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(n)
	return normalizedText(b.String(), maxPageRunes)
}

// Read accepts official article URLs only. The caller binds them to this turn's search results.
func (c *Client) Read(ctx context.Context, pageURL string) (Reference, error) {
	if !official(pageURL) {
		return Reference{}, ErrNoPage
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return Reference{}, err
	}
	doc, err := c.document(req)
	if err != nil {
		return Reference{}, err
	}
	var body, article *html.Node
	var title string
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "title":
			title = normalizedText(visibleText(n), maxTitleRunes)
		case "body":
			body = n
		case "article", "main":
			if article == nil {
				article = n
			}
		}
		if attr(n, "id") == "zoom" {
			article = n
			break
		}
	}
	if article != nil {
		body = article
	}
	if body == nil {
		return Reference{}, ErrNoPage
	}
	text := visibleText(body)
	if text == "" {
		return Reference{}, ErrNoPage
	}
	return Reference{Title: title, URL: pageURL, Checked: time.Now().UTC().Format(time.RFC3339), Excerpt: text}, nil
}
