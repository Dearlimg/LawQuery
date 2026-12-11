// Package deepseek 里的 arguments.go 实现「增量 JSON 字符串解析」。
//
// 背景：模型开启 stream:true 后，submit_answer 的参数是逐 token 到达的，
// 任意时刻都只是一段不完整的 JSON 前缀（例如 {"issues":[{"status":"answered","text":"根据）。
// 用户要看到的是「答案边生成边出现」，因此不能等参数闭合后再 json.Unmarshal，
// 必须在字符到达的当下就把 issues[N].text 里的正文还原出来。
//
// 这是一个只关心单一路径的流式 JSON 词法扫描器：维护容器栈来识别当前位置，
// 只在路径命中 issues[N].text 的字符串值时输出字符。其余字段（status、
// citation_ids、calculation_ids 等）一律跳过，避免把结构化内容混进答案。
package deepseek

import (
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// TextDelta 是从增量参数里实时抽出的答案文本片段。
// Text 已完成 JSON 转义还原；Done 表示某个争点的 text 字段已经闭合。
type TextDelta struct {
	IssueIndex int
	Text       string
	Done       bool
}

const (
	modeNormal = iota
	modeString
	modeEscape
	modeUnicode
)

const (
	roleValue = iota
	roleKey
	roleTargetText
)

// jsonFrame 是容器栈的一层。issues 标记这一层是不是 issues 数组，
// 只有落在 issues 数组里的 text 值才被视为答案正文。
type jsonFrame struct {
	kind   byte // '{' 或 '['
	key    string
	index  int
	issues bool
}

// ArgumentTextExtractor 增量解析碎片化的工具参数，抽出 issues[N].text。
// 它不是完整的 JSON 解析器：只保证「路径识别 + 字符串转义还原」正确，
// 结构合法性仍由参数闭合后的 json.Unmarshal 负责校验。
type ArgumentTextExtractor struct {
	raw []byte
	pos int

	mode        int
	role        int
	stack       []*jsonFrame
	expectValue bool

	keyBuf    strings.Builder
	hexBuf    strings.Builder
	surrogate rune // 待配对的 UTF-16 高代理项

	textBuf   strings.Builder
	textIssue int

	issueIndex int
	deltas     []TextDelta
	closed     bool
}

// NewArgumentTextExtractor 创建解析器。
func NewArgumentTextExtractor() *ArgumentTextExtractor {
	return &ArgumentTextExtractor{issueIndex: -1, textIssue: -1}
}

// Push 喂入一段参数增量，返回本次新增的答案文本片段。
// 片段可以在任意字节处切分，包括 \uXXXX 转义中间或多字节 UTF-8 中间。
func (e *ArgumentTextExtractor) Push(fragment string) []TextDelta {
	if e.closed || fragment == "" {
		return nil
	}
	e.raw = append(e.raw, fragment...)
	e.deltas = nil
	e.scan()
	e.flushText()
	return e.deltas
}

// Close 结束输入并冲出缓冲区里尚未吐出的文本。
// 未闭合的字符串不臆造内容：已经到达的正文照常输出，仅不标记 Done。
func (e *ArgumentTextExtractor) Close() []TextDelta {
	if e.closed {
		return nil
	}
	e.closed = true
	e.deltas = nil
	e.flushText()
	return e.deltas
}

func (e *ArgumentTextExtractor) scan() {
	for e.pos < len(e.raw) {
		var advanced bool
		switch e.mode {
		case modeNormal:
			advanced = e.scanNormal()
		case modeString:
			advanced = e.scanString()
		case modeEscape:
			advanced = e.scanEscape()
		case modeUnicode:
			advanced = e.scanUnicode()
		}
		if !advanced {
			// 当前片段停在不完整转义 / 不完整 UTF-8 处，等下一个片段补齐。
			return
		}
	}
}

func (e *ArgumentTextExtractor) scanNormal() bool {
	ch := e.raw[e.pos]
	e.pos++
	switch ch {
	case '{', '[':
		isIssues := ch == '[' && e.expectValue && e.isIssuesKey()
		e.stack = append(e.stack, &jsonFrame{kind: ch, issues: isIssues})
		e.expectValue = false
	case '}', ']':
		if len(e.stack) > 0 {
			e.stack = e.stack[:len(e.stack)-1]
		}
		e.expectValue = false
	case ':':
		e.expectValue = true
	case ',':
		e.expectValue = false
		if top := e.top(); top != nil && top.kind == '[' {
			top.index++
		}
	case '"':
		e.mode = modeString
		e.keyBuf.Reset()
		e.issueIndex = -1
		switch {
		case !e.expectValue && e.topIsObject():
			e.role = roleKey
		case e.expectValue && e.topIsObject() && e.top().key == "text" && e.inIssues():
			e.role = roleTargetText
			e.issueIndex, _ = e.currentIssueIndex()
		default:
			e.role = roleValue
		}
	default:
		// 字面量（数字 / true / false / null）与空白都不含结构字符，逐字节跳过。
	}
	return true
}

func (e *ArgumentTextExtractor) scanString() bool {
	if e.pos >= len(e.raw) {
		return false
	}
	ch := e.raw[e.pos]
	switch {
	case ch == '\\':
		e.pos++
		e.mode = modeEscape
		return true
	case ch == '"':
		e.pos++
		e.finishString()
		return true
	case ch < utf8.RuneSelf:
		e.pos++
		e.acceptRune(rune(ch))
		return true
	default:
		// 多字节 UTF-8 必须等齐，否则停住等下一个片段。
		r, size := utf8.DecodeRune(e.raw[e.pos:])
		if r == utf8.RuneError && size == 1 {
			return false
		}
		e.pos += size
		e.acceptRune(r)
		return true
	}
}

func (e *ArgumentTextExtractor) scanEscape() bool {
	if e.pos >= len(e.raw) {
		return false
	}
	ch := e.raw[e.pos]
	e.pos++
	e.mode = modeString
	switch ch {
	case 'u':
		e.mode = modeUnicode
		e.hexBuf.Reset()
	case 'n':
		e.acceptRune('\n')
	case 'r':
		e.acceptRune('\r')
	case 't':
		e.acceptRune('\t')
	case 'b':
		e.acceptRune('\b')
	case 'f':
		e.acceptRune('\f')
	default:
		// \" \\ \/ 以及其他平台可能附加的转义，一律按字面字符处理。
		e.acceptRune(rune(ch))
	}
	return true
}

func (e *ArgumentTextExtractor) scanUnicode() bool {
	for e.pos < len(e.raw) && e.hexBuf.Len() < 4 {
		ch := e.raw[e.pos]
		if !isHexDigit(ch) {
			// 非法转义不臆造内容：丢弃这段序列，回到字符串继续扫。
			e.pos++
			e.hexBuf.Reset()
			e.mode = modeString
			return true
		}
		e.hexBuf.WriteByte(ch)
		e.pos++
	}
	if e.hexBuf.Len() < 4 {
		return false // \u 被分片切断，等后续片段
	}
	code, _ := strconv.ParseUint(e.hexBuf.String(), 16, 16)
	e.hexBuf.Reset()
	e.mode = modeString
	r := rune(code)
	if utf16.IsSurrogate(r) {
		if e.surrogate != 0 {
			e.acceptRune(utf16.DecodeRune(e.surrogate, r))
			e.surrogate = 0
		} else {
			e.surrogate = r
		}
		return true
	}
	if e.surrogate != 0 {
		e.surrogate = 0 // 孤立代理项：丢弃，不用替换符污染正文
	}
	e.acceptRune(r)
	return true
}

func (e *ArgumentTextExtractor) acceptRune(r rune) {
	switch e.role {
	case roleKey:
		e.keyBuf.WriteRune(r)
	case roleTargetText:
		if e.textIssue != e.issueIndex {
			e.flushText()
			e.textIssue = e.issueIndex
		}
		e.textBuf.WriteRune(r)
	}
}

func (e *ArgumentTextExtractor) flushText() {
	if e.textBuf.Len() == 0 {
		return
	}
	e.deltas = append(e.deltas, TextDelta{IssueIndex: e.textIssue, Text: e.textBuf.String()})
	e.textBuf.Reset()
}

func (e *ArgumentTextExtractor) finishString() {
	switch e.role {
	case roleKey:
		if top := e.top(); top != nil {
			top.key = e.keyBuf.String()
		}
	case roleTargetText:
		e.flushText()
		e.deltas = append(e.deltas, TextDelta{IssueIndex: e.issueIndex, Done: true})
	}
	e.expectValue = false
	e.mode = modeNormal
	e.role = roleValue
	e.issueIndex = -1
}

func (e *ArgumentTextExtractor) top() *jsonFrame {
	if len(e.stack) == 0 {
		return nil
	}
	return e.stack[len(e.stack)-1]
}

func (e *ArgumentTextExtractor) topIsObject() bool {
	top := e.top()
	return top != nil && top.kind == '{'
}

func (e *ArgumentTextExtractor) isIssuesKey() bool {
	top := e.top()
	return top != nil && top.kind == '{' && top.key == "issues"
}

func (e *ArgumentTextExtractor) inIssues() bool {
	_, ok := e.currentIssueIndex()
	return ok
}

func (e *ArgumentTextExtractor) currentIssueIndex() (int, bool) {
	for i := len(e.stack) - 1; i >= 0; i-- {
		if frame := e.stack[i]; frame.kind == '[' && frame.issues {
			return frame.index, true
		}
	}
	return 0, false
}

func isHexDigit(ch byte) bool {
	return (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
}
