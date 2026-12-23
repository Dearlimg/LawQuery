package consultation

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

const (
	maxCorrections   = 2
	answerCountRule  = "/properties/issues/maxItems"
	answerLengthRule = "/properties/issues/items/properties/text/maxLength"
)

func answerLengthError(e agent.Event) bool {
	isAnswer := e.Tool == submitAnswer || e.Tool == "review_answer"
	return isAnswer && e.ValidationRule == answerLengthRule
}

func answerCountMessage() string {
	return "答复超过 " + strconv.Itoa(maxIssues) + " 段上限"
}

func answerLengthMessage() string {
	return "单段答复超过 " + strconv.Itoa(maxIssueRunes) + " 个字符"
}

type correction struct {
	OK      bool            `json:"ok"`
	Error   status.Code     `json:"error"`
	Field   string          `json:"field"`
	Message string          `json:"message"`
	Example json.RawMessage `json:"correct_example"`
}

var examples = map[string]string{
	listStatutes:    `{"offset":0}`,
	searchStatutes:  `{"query":"合同履行","applicable_date":"2024-02-29"}`,
	lookupStatute:   `{"name":"示例法","article":"第十二条"}`,
	getEvidence:     `{"ids":["a","b"]}`,
	calculateValues: `{"issue_id":"p1","operation":"calendar_days_between","fact_ids":["fact-x-1","fact-x-2"]}`,
	"web_search":    `{"query":"公开检索词"}`,
	openPage:        `{"id":"w1"}`,
	searchCases:     `{"query":"争议事实"}`,
	submitAnswer:    `{"issues":[{"issue_id":"p1","status":"needs_clarification","text":"请补充相关事实。","citation_ids":[]}]}`,
	"review_issues": `{"checks":[{"index":0,"verdict":"question","quotes":[],"facts":[]}]}`,
}

// Resolve only paths from the trusted schema. Never echo arbitrary input keys or values.
func parameterError(event agent.Event, params json.RawMessage) correction {
	if event.ValidationRule == answerCountRule && (event.Tool == submitAnswer || event.Tool == "review_answer") {
		return correction{
			Error: event.Code, Field: "$.issues",
			Message: answerCountMessage() + "。只保留与本次诉求直接相关的内容，删去扩展话题和重复建议，保留原事项编号，提交整稿。",
			Example: json.RawMessage(examples[submitAnswer]),
		}
	}
	if answerLengthError(event) {
		return correction{
			Error: event.Code, Field: "$.issues[].text",
			Message: answerLengthMessage() + "。删去次要内容和重复总结，按独立结论拆分为多个短项，" +
				"每项只引对应原文。保留原编号，最多 " + strconv.Itoa(maxIssues) + " 项，已满时只精简原项。提交整稿。示例编号请替换。",
			Example: json.RawMessage(`{"issues":[` +
				`{"issue_id":"p1","status":"answered","text":"第一项结论。","citation_ids":["a"]},` +
				`{"issue_id":"p2","status":"answered","text":"第二项结论。","citation_ids":["b"]}]}`),
		}
	}
	name := event.Tool
	if name == "review_answer" {
		name = submitAnswer
	}
	rule := event.ValidationRule
	field := "$"
	var node map[string]any
	_ = json.Unmarshal(params, &node)
	keys := strings.Split(strings.TrimPrefix(rule, "/"), "/")
	for i := 0; i < len(keys)-1; i++ {
		switch keys[i] {
		case "properties":
			i++
			props, _ := node["properties"].(map[string]any)
			node, _ = props[keys[i]].(map[string]any)
			field += "." + keys[i]
		case "items":
			field += "[]"
			node, _ = node["items"].(map[string]any)
		}
	}
	constraint := keys[len(keys)-1]
	desc, _ := node["description"].(string)
	msg := "请按工具定义传入 JSON 对象"
	switch {
	case strings.Contains(rule, "/oneOf"):
		field = "$.id | $.ids"
		msg = "id 和 ids 必须且只能传一个"
	case constraint == "required":
		required, _ := node["required"].([]any)
		names := make([]string, 0, len(required))
		for _, key := range required {
			if k, ok := key.(string); ok {
				names = append(names, k)
			}
		}
		if len(names) == 1 {
			field += "." + names[0]
		}
		msg = "请补齐必填字段 " + strings.Join(names, "、")
	case constraint == "additionalProperties":
		msg = "含未定义字段，只传 properties 中列出的参数"
	case constraint == "payload_size":
		msg = "参数超过 16 KiB，请缩短或分批调用"
	case constraint == "json_object":
		msg = "只传一个合法 JSON 对象，不要数组、代码围栏或尾随内容"
	case rule == "":
		msg = "请检查字段组合和本轮可用编号"
	case node[constraint] != nil:
		limit, _ := json.Marshal(node[constraint])
		msg = desc + "，要求 " + constraint + "=" + string(limit)
	}
	return correction{Error: event.Code, Field: field, Message: msg, Example: json.RawMessage(examples[name])}
}

// Hooks belong to a single request. The runner still owns tool validation, dispatch,
// accounting and the decision to accept a terminal call.
type correctionHooks struct {
	params    map[string]json.RawMessage
	failures  map[string]int
	batch     map[string]bool
	succeeded map[string]bool
	pending   map[string]correction
	stop      context.CancelFunc
}

func newCorrectionHooks(tools []agent.Tool, stop context.CancelFunc) *correctionHooks {
	h := &correctionHooks{
		params: map[string]json.RawMessage{}, failures: map[string]int{}, batch: map[string]bool{}, succeeded: map[string]bool{},
		pending: map[string]correction{}, stop: stop,
	}
	for _, t := range tools {
		h.params[t.Definition.Name] = t.Definition.Parameters
	}
	return h
}

func (h *correctionHooks) observe(e agent.Event) {
	switch e.Kind {
	case agent.EventModel:
		if e.Code == status.OK {
			clear(h.pending)
			for tool := range h.succeeded {
				if !h.batch[tool] {
					delete(h.failures, tool)
				}
			}
			clear(h.succeeded)
			clear(h.batch)
		}
	case agent.EventTool:
		// A content revision has already passed argument validation.
		if e.Code == status.OK || (e.Tool == submitAnswer && e.Code == status.NeedsReview) {
			h.succeeded[e.Tool] = true
		}
		if e.Code != status.InvalidArguments {
			return
		}
		h.pending[e.CallID] = parameterError(e, h.params[e.Tool])
		if h.batch[e.Tool] {
			return
		}
		h.batch[e.Tool] = true
		h.failures[e.Tool]++
		if h.failures[e.Tool] > maxCorrections {
			h.stop()
		}
	}
}

// Include the extra serialized bytes in the runner's next preflight reservation.
func (h *correctionHooks) reserve() agent.Reserve {
	var n agent.Reserve
	for _, c := range h.pending {
		raw, _ := json.Marshal(c)
		encoded, _ := json.Marshal(string(raw))
		n.Tokens += len(encoded)
	}
	return n
}

func (h *correctionHooks) beforeModel(req agent.Request) agent.Request {
	if len(h.pending) == 0 {
		return req
	}
	req.Messages = slices.Clone(req.Messages)
	for i := len(req.Messages) - 1; i >= 0; i-- {
		m := &req.Messages[i]
		if m.Role != agent.RoleTool {
			break
		}
		c, ok := h.pending[m.ToolCallID]
		if !ok {
			continue
		}
		var rejected struct {
			Hint string `json:"hint"`
		}
		if json.Unmarshal([]byte(m.Content), &rejected) == nil && rejected.Hint != "" {
			var problem paramProblem
			if json.Unmarshal([]byte(rejected.Hint), &problem) == nil && problem.Field != "" {
				c.Field = problem.Field
				c.Message = problem.Message
			}
		}
		raw, _ := json.Marshal(c)
		m.Content = string(raw)
	}
	return req
}

type paramProblem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Rejection.Hint is the existing tool protocol's trusted string channel.
func invalidParam(path, message string) agent.Rejection {
	hint, _ := json.Marshal(paramProblem{Field: "$." + path, Message: message})
	return agent.Rejection{Code: status.InvalidArguments, Hint: string(hint)}
}
