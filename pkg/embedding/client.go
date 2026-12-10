package embedding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const maxResponseBytes = 1 << 20

// Kind selects the text role in a DashScope embedding request.
type Kind string

const (
	Document Kind = "document"
	Query    Kind = "query"
)

type Client struct {
	profile Profile
	key     string
	http    *http.Client
}

func New(profile Profile, key string, timeout time.Duration) *Client {
	return &Client{
		profile: profile,
		key:     strings.TrimSpace(key),
		http: &http.Client{
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

type requestInput struct {
	Texts []string `json:"texts"`
}

type requestParameters struct {
	Dimension  int    `json:"dimension"`
	TextType   Kind   `json:"text_type"`
	OutputType string `json:"output_type"`
}

// Embed requests a single dense vector from DashScope.
func (c *Client) Embed(ctx context.Context, input string, kind Kind) ([]float32, error) {
	if err := c.profile.Validate(); err != nil {
		return nil, err
	}
	if c.key == "" || c.http == nil || c.http.Timeout <= 0 {
		return nil, errors.New("embedding client requires credentials and a positive timeout")
	}
	if strings.TrimSpace(input) == "" {
		return nil, errors.New("embedding text is empty")
	}
	if kind != Document && kind != Query {
		return nil, errors.New("invalid embedding text type")
	}
	body, err := json.Marshal(struct {
		Model      string            `json:"model"`
		Input      requestInput      `json:"input"`
		Parameters requestParameters `json:"parameters"`
	}{
		Model:      c.profile.Model,
		Input:      requestInput{Texts: []string{input}},
		Parameters: requestParameters{Dimension: c.profile.Dimensions, TextType: kind, OutputType: "dense"},
	})
	if err != nil {
		return nil, errors.New("encode embedding request")
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		c.profile.Endpoint,
		bytes.NewReader(body),
	)
	if err != nil {
		return nil, errors.New("create embedding request")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(req)
	if err != nil {
		return nil, safeRequestError(err, "embedding request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embedding provider returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return nil, safeRequestError(err, "read embedding response")
	}
	if len(data) > maxResponseBytes {
		return nil, errors.New("embedding response exceeds size limit")
	}
	return decodeVector(data)
}

func decodeVector(data []byte) ([]float32, error) {
	var response struct {
		Output struct {
			Embeddings []struct {
				Embedding []json.RawMessage `json:"embedding"`
			} `json:"embeddings"`
		} `json:"output"`
	}
	if err := json.Unmarshal(data, &response); err != nil || len(response.Output.Embeddings) != 1 {
		return nil, errors.New("malformed embedding response")
	}
	values := response.Output.Embeddings[0].Embedding
	if len(values) != Dimensions {
		return nil, errors.New("embedding vector has wrong dimensions")
	}
	vector := make([]float32, Dimensions)
	nonzero := false
	for i, raw := range values {
		value, err := strconv.ParseFloat(string(raw), 32)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, errors.New("embedding vector has invalid coordinates")
		}
		vector[i] = float32(value)
		nonzero = nonzero || vector[i] != 0
	}
	if !nonzero {
		return nil, errors.New("embedding vector is zero")
	}
	return vector, nil
}

func safeRequestError(err error, message string) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		// Transport errors may include sensitive endpoint or header values.
		return errors.New(message)
	}
}
