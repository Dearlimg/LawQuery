package consultation

import _ "embed"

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
	reviewPrompt string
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
