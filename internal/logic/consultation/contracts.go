package consultation

import (
	"encoding/json"
	"strconv"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

const lookupStatute = "lookup_statute"

// These definitions are shared by the provider and the runner's JSON Schema validator.
type schema map[string]any

func definition(name, desc string, params schema) agent.Definition {
	data, err := json.Marshal(params)
	if err != nil {
		panic(err)
	}
	return agent.Definition{Name: name, Description: desc, Parameters: data}
}

func object(fields schema, required ...string) schema {
	result := schema{"type": "object", "additionalProperties": false, "properties": fields}
	if len(required) > 0 {
		result["required"] = required
	}
	return result
}

func textParam(desc string, maxLen int) schema {
	return schema{"type": "string", "description": desc, "minLength": 1, "maxLength": maxLen, "pattern": `\S`}
}

func choice(desc string, options ...string) schema {
	return schema{"description": desc, "type": "string", "enum": options}
}

func list(desc string, item schema, limit int) schema {
	return schema{"description": desc, "type": "array", "items": item, "maxItems": limit}
}

func identifiers(desc string, minimum, maximum int) schema {
	ids := list(desc, schema{"type": "string", "minLength": 1, "maxLength": 128, "pattern": `^\S+$`}, maximum)
	ids["uniqueItems"] = true
	ids["minItems"] = minimum
	return ids
}

func dateParam() schema {
	return schema{
		"type": "string", "format": "date", "description": "已知适用日 YYYY-MM-DD，未知省略",
		"pattern": `^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])$`,
	}
}

func searchSchema() schema {
	return object(schema{
		"query":           textParam("本轮需要核实的问题，不含身份信息", maxSearchRunes),
		"applicable_date": dateParam(),
	}, "query")
}

func lookupSchema() schema {
	return object(schema{
		"name":            textParam("法规全称或已收录别名", MaxSourceNameRunes),
		"article":         textParam("条号，如第十二条、12、12-1", MaxArticleRunes),
		"applicable_date": dateParam(),
	}, "name", "article")
}

func readSchema() schema {
	id := textParam("本轮候选 ID，和 ids 二选一", 128)
	id["pattern"] = `^\S+$`
	params := object(schema{"id": id, "ids": identifiers("本轮不同候选 ID，和 id 二选一，最多 10 条", 1, maxCitations)})
	params["oneOf"] = []schema{{"required": []string{"id"}}, {"required": []string{"ids"}}}
	return params
}

func calculationSchema() schema {
	return object(schema{
		"issue_id":      textParam("对应的答复事项编号", maxIssueIDRunes),
		"confirmed_cny": schema{"type": "boolean", "description": "求和须确认均为确定人民币金额后传 true"},
		"operation":     choice("日期差或金额求和", calendarDays, sumAmounts),
		"fact_ids":      identifiers("本轮数字 ID，日期按起止顺序给两个", 2, maxMathFacts),
	}, "issue_id", "operation", "fact_ids")
}

func answerSchema(signedIn, reviewed bool) schema {
	states := []string{string(status.Answered), string(status.NeedsClarification), string(status.NeedsReview),
		string(status.OutOfScope), string(status.InsufficientEvidence)}
	stateDescription := "本段答复状态"
	if reviewed {
		states = append(states, string(status.Guidance))
		stateDescription = "实操建议用 guidance，法律判断用 answered，按段区分"
	}
	part := object(schema{
		"issue_id": textParam("每段编号互不重复，初次可省略，修订沿用原编号", maxIssueIDRunes),
		"topic":    choice("可选主题", "labor", "injury", "rental", "contract", "family", "inheritance", "property", "personality", "civil_general", "tort"),
		"status":   choice(stateDescription, states...),
		"text": schema{
			"type": "string", "maxLength": maxIssueRunes,
			"description": "一项只写一个行动及必要条件，概览每项用一句话。逐句核对本项引用，连括号里的附带判断也必须有直接原文，否则删去。最多 " + strconv.Itoa(maxIssueRunes) + " 个字符",
		},
		"citation_ids":    identifiers("answered 必填已读法条 id，无引用可省略", 0, maxCitations),
		"calculation_ids": identifiers("本事项计算结果 ID", 0, maxCalculations),
		"gap": choice("缺少的依据类别", "other_costs", "inspection_fee", "court_fee", "legal_aid", "materials",
			"trial_time", "duration", "location", "procedure", "law"),
	}, "status", "text")
	if reviewed {
		part["properties"].(schema)["web_ids"] = identifiers("guidance 引用 open_page 已读片段编号", 0, 3)
	}
	issues := list("按展示顺序提交。单一目标概览优先三项：实操准备、最直接的解决途径、备选途径。按需追问。最多 "+strconv.Itoa(maxIssues)+" 项，超出时删减次要内容", part, maxIssues)
	issues["minItems"] = 1
	params := schema{"issues": issues, "note": schema{"type": "string", "description": "可选事项摘要", "maxLength": maxEventRunes}}
	if signedIn {
		memory := object(schema{
			"scope": choice("生效范围", "account", "conversation"),
			"kind":  choice("账号偏好类型或会话事实 fact", "language", "tone", "detail", "structure", "fact"),
			"quote": textParam("本轮用户连续原话", MaxPreferenceRunes),
		}, "scope", "kind", "quote")
		memory["description"] = "待用户确认的记忆提议"
		params["memory_suggestion"] = memory
	}
	return object(params, "issues")
}

func reviewSchema(withReferences, withParts bool) schema {
	anchor := object(schema{
		"id":    textParam("本段来源 ID", 128),
		"quote": schema{"type": "string", "description": "连续原文短摘", "minLength": minAnchorRunes, "maxLength": maxIssueRunes},
	}, "id", "quote")
	options := []string{"rule", "applied", "question", "missing_fact", "missing_condition",
		"wrong_scope", "unsupported", "unrelated", "mixed"}
	if withReferences {
		options = append(options, "reference")
	}
	verdict := choice("法条用 rule 或 applied，无引用用 question，未通过请选具体原因", options...)
	facts := list("必要的用户原话，无则 []", schema{
		"type": "string", "minLength": minAnchorRunes, "maxLength": MaxQuestionRunes,
	}, maxMathFacts)
	check := object(schema{
		"index":        schema{"description": "照抄 expected_indices 中的编号，不得重排编号", "type": "integer", "minimum": 0, "maximum": maxIssues - 1},
		"reason":       schema{"description": "未通过的理由", "type": "string", "maxLength": maxEventRunes},
		"verdict":      verdict,
		"facts":        facts,
		"fact_sources": list("原话重复时按 facts 顺序填 message_id 或 current", textParam("来源", 128), maxMathFacts),
		"quotes":       list("逐条引文，无则 []", anchor, maxCitations),
	}, "index", "verdict", "quotes", "facts")
	if withParts {
		check["properties"].(schema)["unsupported_parts"] = list("仅 mixed，缺依据的 parts 序号，从 1 起", schema{"type": "integer", "minimum": 1, "maximum": maxIssueRunes}, maxIssueRunes)
		check["properties"].(schema)["proof"] = list("有 parts 且通过时，逐句给直接支持它的法条 ID，同序等长，可重复。缺依据判 mixed。", textParam("来自本段 quotes 的 ID", 128), maxIssueRunes)
	}
	checks := list("每段恰好一次", check, maxIssues)
	checks["minItems"] = 1
	fields := wholeFields()
	fields["checks"] = checks
	return object(fields, "checks")
}
