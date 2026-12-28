package consultation

import (
	_ "embed"
	"strings"
)

var (
	//go:embed prompts/research.md
	researchPrompt string
	//go:embed prompts/revision.md
	revisionPrompt string

	//go:embed prompts/memory.md
	memoryPrompt string

	//go:embed prompts/role.md
	rolePrompt string

	//go:embed prompts/retrieval.md
	retrievalPrompt string

	//go:embed prompts/answer.md
	answerPrompt string

	//go:embed prompts/referenceReview.md
	referenceReviewPrompt string
	//go:embed prompts/reviewPrompt.md
	reviewTemplate string
	reviewPrompt   = strings.NewReplacer(
		"{{format}}", "参数只写一个 JSON 对象，checks 数组内每项用独立对象，whole 是与 checks 同级的字符串。",
		"{{example}}", "，包括括号里的补充。即使常识正确，也必须由本段引文直接支持；例如途径条款不能证明免费或具体受理地点。",
	).Replace(reviewTemplate)
	compactReviewPrompt = strings.NewReplacer("{{format}}", "", "{{example}}", "。").Replace(reviewTemplate)
	//go:embed prompts/whole.md
	wholePrompt string

	//go:embed prompts/tools/submit.md
	submitDescription string

	//go:embed prompts/tools/search.md
	searchDescription string

	//go:embed prompts/tools/read.md
	readDescription string

	//go:embed prompts/tools/calculate.md
	calculateDescription string

	//go:embed prompts/tools/web.md
	webDescription string

	//go:embed prompts/tools/review.md
	reviewDescription string

	systemPrompt = rolePrompt + retrievalPrompt + answerPrompt
)
