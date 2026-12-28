// Package rerank implements DashScope text reranking. Only input positions
// are accepted from the provider, never replacement text or references.
package rerank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"
)

const endpoint = "https://dashscope.aliyuncs.com/api/v1/services/rerank/text-rerank/text-rerank"
const maxResponse = 64 << 10

type Client struct {
	key, model, url string
	http            *http.Client
}

func New(key, model string, timeout time.Duration) *Client {
	return &Client{key: key, model: model, url: endpoint, http: &http.Client{
		Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *Client) Rank(ctx context.Context, query string, docs []string) ([]int, error) {
	body, err := json.Marshal(map[string]any{
		"model": c.model, "input": map[string]any{"query": query, "documents": docs},
		"parameters": map[string]any{"top_n": len(docs), "return_documents": false},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("rerank HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return nil, err
	}
	var reply struct {
		Code   string
		Output struct {
			Results []struct {
				Index *int
				Score *float64 `json:"relevance_score"`
			}
		}
	}
	invalid := errors.New("invalid rerank response")
	if len(data) > maxResponse || json.Unmarshal(data, &reply) != nil || reply.Code != "" || len(reply.Output.Results) != len(docs) {
		return nil, invalid
	}
	order := make([]int, len(docs))
	seen := make([]bool, len(docs))
	previous := 1.0
	tieStart := 0
	for i, row := range reply.Output.Results {
		if row.Index == nil || *row.Index < 0 || *row.Index >= len(docs) || seen[*row.Index] ||
			row.Score == nil || *row.Score < 0 || *row.Score > previous {
			return nil, invalid
		}
		// Preserve fusion rank within equal scores before the top-K cut.
		if *row.Score != previous {
			slices.Sort(order[tieStart:i])
			tieStart = i
		}
		previous = *row.Score
		seen[*row.Index] = true
		order[i] = *row.Index
	}
	slices.Sort(order[tieStart:])
	return order, nil
}
