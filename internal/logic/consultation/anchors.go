package consultation

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"LawQuery/internal/logic/agent"
)

// References exist only in one packed request. They locate text; they never
// establish applicability or grant access to an uncited document.
type reviewAnchors map[string]passageQuote

func draftID(issues []Issue) string {
	raw, _ := json.Marshal(issues)
	return fmt.Sprintf("%x", sha256.Sum256(raw))[:10]
}

func (in reviewInput) pack(limits agent.Limits, tool agent.Definition) (agent.Turn, []reviewClaim, reviewAnchors) {
	turn, sent := in.fit(limits, tool)
	if len(sent) == 0 || in.draft == "" {
		return turn, sent, nil
	}
	var view reviewInput
	if json.Unmarshal([]byte(turn.Question.Content), &view) != nil || len(view.Statutes) == 0 {
		return turn, sent, nil
	}
	anchors := reviewAnchors{}
	for id, doc := range view.Statutes {
		var marked strings.Builder
		start := 0
		ordinal := 0
		for offset, r := range doc.Excerpt {
			if !strings.ContainsRune("。；！？\n", r) {
				continue
			}
			end := offset + len(string(r))
			markSegment(&marked, anchors, in.draft, id, ordinal, doc.Excerpt[start:end])
			start = end
			ordinal++
		}
		markSegment(&marked, anchors, in.draft, id, ordinal, doc.Excerpt[start:])
		doc.Excerpt = marked.String()
		view.Statutes[id] = doc
	}
	if len(anchors) == 0 {
		return turn, sent, nil
	}
	raw, _ := json.Marshal(view)
	tagged := turn
	tagged.System = slices.Clone(turn.System)
	tagged.System[0].Content += "\n原文中【@编号】标记其后的片段。quotes 的 id 仍填本段来源 ID，quote 优先填直接支持该判断的片段编号（含 @，不含括号），也可逐字短摘。编号不能替代语义核验。"
	tagged.Question.Content = string(raw)
	cost := agent.EstimateRequest(agent.Request{Messages: []agent.Message{tagged.System[0], tagged.Question}, Tools: []agent.Definition{tool}, MaxOutput: limits.MaxOutput})
	if cost > limits.Tokens {
		return turn, sent, nil
	}
	return tagged, sent, anchors
}

func markSegment(out *strings.Builder, anchors reviewAnchors, draft, id string, index int, raw string) {
	text := strings.TrimSpace(raw)
	if n := len([]rune(text)); n >= minAnchorRunes && n <= maxIssueRunes {
		key := fmt.Sprintf("@%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d/%s", draft, id, index, text))))[:11]
		anchors[key] = passageQuote{ID: id, Quote: text}
		out.WriteString("【" + key + "】")
	}
	out.WriteString(raw)
}

func (a reviewAnchors) resolve(batch judgments) (resolved, invalid int) {
	for _, check := range batch.Checks {
		for i, q := range check.Quotes {
			key := strings.TrimSpace(q.Quote)
			if !strings.HasPrefix(key, "@") {
				continue
			}
			ref, ok := a[key]
			if !ok || ref.ID != q.ID {
				invalid++
				check.Quotes[i].Quote = ""
				continue
			}
			resolved++
			check.Quotes[i] = ref
		}
	}
	return resolved, invalid
}
