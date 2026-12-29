package consultation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"LawQuery/internal/logic/agent"
)

// Record only the shape of an invalid verifier response. Do not retain
// arguments, guess missing syntax, or merge multiple verdict objects.
type reviewFormat struct {
	agent.Model
	category string
}

func (p *reviewFormat) Complete(ctx context.Context, r agent.Request) (agent.Response, error) {
	response, err := p.Model.Complete(ctx, r)
	if err == nil && len(response.Message.ToolCalls) == 1 {
		raw := response.Message.ToolCalls[0].Function.Arguments
		if len(raw) <= agent.MaxToolPayload {
			p.category = reviewJSONShape(raw)
		}
	}
	return response, err
}

func reviewJSONShape(raw string) string {
	dec := json.NewDecoder(strings.NewReader(raw))
	var first json.RawMessage
	if err := dec.Decode(&first); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return "incomplete"
		}
		return "syntax"
	}
	if first[0] != '{' {
		return "non_object"
	}
	switch dec.Decode(new(json.RawMessage)) {
	case io.EOF:
		return "object"
	case nil:
		return "multiple"
	default:
		return "trailing"
	}
}

func (p *reviewFormat) hint() string {
	switch p.category {
	case "multiple", "non_object":
		return "。全部判定合并在同一个对象的 checks 数组内，只调用一次。"
	case "incomplete":
		return "。上次参数未闭合，缩短 reason 和摘录，完整关闭数组和对象。"
	case "syntax", "trailing":
		return "。检查字段引号、逗号和括号，不附加解释。"
	}
	return ""
}
