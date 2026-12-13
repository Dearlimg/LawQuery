package consultation

import _ "embed"

var (
	//go:embed prompts/role.md
	rolePrompt string

	//go:embed prompts/retrieval.md
	retrievalPrompt string

	//go:embed prompts/answer.md
	answerPrompt string

	//go:embed prompts/reviewPrompt.md
	reviewPrompt string

	//go:embed prompts/repairPrompt.md
	repairPrompt string

	//go:embed prompts/singleRepairHint.md
	singleRepairHint string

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

	//go:embed prompts/tools/singleRepair.md
	singleRepairDescription string

	systemPrompt = rolePrompt + retrievalPrompt + answerPrompt
)
