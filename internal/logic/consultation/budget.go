package consultation

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

const (
	// Conservative wire-byte allowances for the base and extended system hints.
	budgetHintBytes        = 192
	reviewHintBytes        = 768
	forecastParagraphRunes = 120
	maxReviewShareDivisor  = 3
	remainingShareDivisor  = 2
)

// The runner is the sole hard limit. This mirror reports actual usage,
// including nested reviews, and changes only the next request's reservation.
type turnBudget struct {
	left, held    agent.Reserve
	feedback      *answerFeedback
	progress      retrievalProgress
	deadline      time.Time
	submitCost    int
	slowestSearch time.Duration
}

func (h *turnHooks) useBudget(tools []agent.Tool, limits agent.Limits) *turnBudget {
	b := &turnBudget{left: agent.Reserve{ModelCalls: limits.ModelCalls, ToolCalls: limits.ToolCalls, Tokens: limits.Tokens}}
	for i := range tools {
		check := tools[i].Check
		if check == nil {
			continue
		}
		tools[i].Check = func(ctx context.Context, payload json.RawMessage, used agent.Result) agent.ToolCheck {
			result := check(ctx, payload, used)
			b.chargeCheck(result.Usage)
			return result
		}
	}
	h.events = append(h.events, func(e agent.Event) {
		switch e.Kind {
		case agent.EventModel:
			b.left.ModelCalls--
			b.left.Tokens -= e.Tokens
			if e.Code == status.OK {
				b.progress.lastHint = ""
			}
		case agent.EventTool:
			b.left.ToolCalls--
			if e.Tool == searchStatutes && e.Code == status.OK {
				b.slowestSearch = max(b.slowestSearch, e.Duration)
			}
		}
	})
	h.before = append(h.before, b.beforeModel)
	h.reserves = append(h.reserves, b.reserve)
	return b
}

func (b *turnBudget) chargeCheck(usage agent.Result) {
	b.left.ModelCalls -= usage.ModelCalls
	b.left.ToolCalls -= usage.ToolCalls
	b.left.Tokens -= usage.Tokens
	f := b.feedback
	if f == nil || usage.ModelCalls == 0 {
		return
	}
	if a := f.state.audit; a != nil && a.logger != nil {
		a.logger.Info("consultation review usage", "run_id", a.runID, "phase", "review",
			"review_estimated_tokens", f.draftPlan.Tokens, "review_estimated_batches", f.draftPlan.ModelCalls,
			"review_used_tokens", usage.Tokens, "review_batches", usage.ModelCalls)
	}
}

// The first request cannot drop optional tools to make room for review.
// History is optional. The runner decides how much of it fits.
func initialEstimate(turn agent.Turn, tools []agent.Tool, maxOutput int) int {
	req := agent.Request{Messages: slices.Concat(turn.System, turn.Context, []agent.Message{turn.Question}), MaxOutput: maxOutput}
	for _, tool := range tools {
		req.Tools = append(req.Tools, tool.Definition)
	}
	return agent.EstimateRequest(req)
}

func (b *turnBudget) reserve() agent.Reserve {
	f := b.feedback
	if f == nil {
		return agent.Reserve{Tokens: budgetHintBytes}
	}
	b.held = agent.Reserve{}
	if len(f.approved) == 0 {
		target := f.forecast(&b.progress)
		// Keep room for an actual submission. If forecasts exceed the available
		// budget, the real reviewer still packs independent claims that fit.
		calls := min(target.ModelCalls, max(1, b.left.ModelCalls-1), max(1, b.left.ToolCalls-1))
		room := max(0, b.left.Tokens-b.submitCost-reviewHintBytes-b.progress.pendingBytes)
		tokens := min(target.Tokens, f.service.limits.Tokens/maxReviewShareDivisor, b.left.Tokens/remainingShareDivisor, room)
		b.held = agent.Reserve{ModelCalls: calls, ToolCalls: calls, Tokens: tokens}
	}
	r := b.held
	r.Tokens += reviewHintBytes
	return r
}

// Keep scheduler jitter out of otherwise identical model requests.
const submissionWindow = 15 * time.Second

func remainingTimeHint(left time.Duration) string {
	const (
		urgent = 5 * time.Second
		short  = submissionWindow
	)
	switch {
	case left <= urgent:
		return "剩余时间不足或等于5秒。"
	case left <= short:
		return "剩余时间在5至15秒。"
	default:
		return "剩余时间超过15秒。"
	}
}

func (b *turnBudget) beforeModel(r agent.Request) agent.Request {
	if len(r.Messages) == 0 || r.Messages[0].Role != agent.RoleSystem {
		return r
	}
	r.Messages = slices.Clone(r.Messages)
	if f := b.feedback; f != nil {
		b.progress.advance(f.state.audit)
		r = b.progress.limitEmptySearches(r)
	}
	finalOnly := len(r.Tools) == 1 && r.Tools[0].Name == submitAnswer
	hint := fmt.Sprintf("\n含本次及复核的剩余上限（模型次数/工具次数/累计 token）%d/%d/%d。", b.left.ModelCalls, b.left.ToolCalls, b.left.Tokens)
	if f := b.feedback; f != nil {
		b.submitCost = terminalEstimate(r)
		left := agent.Reserve{
			ModelCalls: max(0, b.left.ModelCalls-b.held.ModelCalls-1),
			ToolCalls:  max(0, b.left.ToolCalls-b.held.ToolCalls-1),
			Tokens:     max(0, b.left.Tokens-b.held.Tokens-b.submitCost-reviewHintBytes),
		}
		if finalOnly {
			left = agent.Reserve{}
		}
		remaining := time.Until(b.deadline)
		ms := max(0, remaining.Milliseconds())
		hint += fmt.Sprintf("复核预留%d/%d/%d，扣除提交后可探索约%d/%d/%d。%s", b.held.ModelCalls, b.held.ToolCalls, b.held.Tokens, left.ModelCalls, left.ToolCalls, left.Tokens, remainingTimeHint(remaining))
		tight := min(left.ModelCalls, left.ToolCalls) <= 1 || left.Tokens < b.submitCost
		// A slow search can consume the last opportunity for review. Signal
		// the risk without taking away the agent's ability to close a critical gap.
		timeRisk := !b.deadline.IsZero() && remaining <= submissionWindow+b.slowestSearch
		gap := b.progress.coverageGap()
		if gap {
			// Replace generic exploration prompts instead of stacking conflicting advice.
			hint += b.progress.lastHint
			if b.progress.catalogComplete {
				hint += "已见完整目录。核对别名和日期后，目录外法规勿再换词查找。改用已收录的直接依据，注明未核实的范围。"
			} else {
				hint += "精查落空或候选高度重复，不等于法律不存在。"
			}
			if !finalOnly && f.reviewed == 0 && !timeRisk && !b.progress.catalogComplete {
				hint += "已有直接依据就提交，停止同义改写。仅新线索或尚未调查的独立诉求值得补查。"
			}
			hint += "能解决当前诉求的直接依据已读到就提交。一个有依据的请求也可独立回答，不必凑多条途径。未查到的附加途径不借用相邻法条。"
		} else {
			hint += b.progress.hint(finalOnly, tight || timeRisk)
		}
		if !gap && !finalOnly && b.progress.statuteRounds > 0 {
			if timeRisk {
				hint += "再检索可能来不及复核。优先提交有依据的部分或追问，勿补猜。"
			} else if advice := b.progress.explorationHint(); advice != "" && f.reviewed == 0 {
				hint += advice
			} else if b.progress.stalled == 1 {
				hint += "本轮无新增，请先检查已读依据，仅补查关键缺口。"
			} else if len(b.progress.read) > 0 && f.reviewed == 0 {
				hint += "先判断已有依据能否回答原问题。足够就直接提交，避免逐条重复精查。"
			}
		}
		if !gap && len(b.progress.read) > 0 && f.reviewed == 0 {
			hint += "概览只写准备动作和直接途径。建议段不解释法律后果。每条途径一句话，条件和结论都要有本段依据。"
		}
		if f.reviewed > 0 {
			hint += fmt.Sprintf("最近复核通过%d项，待修正%d项。", f.accepted, f.reviewed-f.accepted)
			if len(f.rejectedDraft) > 0 {
				hint += "整稿需修正。"
			}
		}
		if a := f.state.audit; a != nil && a.logger != nil {
			a.logger.Info("consultation budget", "run_id", a.runID, "remaining_ms", ms, "review_reserved_tokens", b.held.Tokens, "review_reserved_calls", b.held.ModelCalls, "explore_tokens", left.Tokens, "submit_estimate", b.submitCost)
		}
	}
	if finalOnly {
		hint += "本次仅可提交，单独调用 submit_answer。"
	}
	r.Messages[0].Content += hint
	return r
}

func terminalEstimate(req agent.Request) int {
	for _, d := range req.Tools {
		if d.Name == submitAnswer {
			req.Tools = []agent.Definition{d}
			return agent.EstimateRequest(req)
		}
	}
	return 0
}

// Before the first draft, budget for up to one complete source per possible
// paragraph. Long sources come first so map iteration cannot change the hold.
func (f *answerFeedback) forecast(p *retrievalProgress) agent.Reserve {
	docs := maps.Clone(p.read)
	for _, doc := range p.pending {
		docs[doc.ID] = doc
	}
	if f.draftPlan.ModelCalls > 0 && len(docs) == f.draftReads {
		return f.draftPlan
	}
	ordered := slices.Collect(maps.Values(docs))
	slices.SortFunc(ordered, func(a, b candidate) int {
		if n := cmp.Compare(len(b.Excerpt), len(a.Excerpt)); n != 0 {
			return n
		}
		return cmp.Compare(a.ID, b.ID)
	})
	data := reviewInput{Question: f.state.question, Matter: f.matter, Statutes: docs, Recent: f.history}
	text := strings.Repeat("字", forecastParagraphRunes)
	for i, doc := range ordered[:min(len(ordered), maxIssues)] {
		data.Claims = append(data.Claims, reviewClaim{Index: i, Text: text, IDs: []string{doc.ID}, Reference: doc.DocumentType != corpus.DocumentStatute})
	}
	if len(data.Claims) == 0 {
		data.Claims = []reviewClaim{{Text: text, Question: true}}
	}
	data.ParagraphCount = len(data.Claims)
	plan := data.estimate(f.service.limits)
	plan.Tokens = max(plan.Tokens, f.draftPlan.Tokens)
	plan.ModelCalls = max(plan.ModelCalls, f.draftPlan.ModelCalls)
	plan.ToolCalls = plan.ModelCalls
	return plan
}

// Forecast the same complete, source-preserving batches as review. Include
// maximum output for each request but never bill a forecast as actual usage.
func (in reviewInput) estimate(limits agent.Limits) agent.Reserve {
	var plan agent.Reserve
	in.Reviewed = maps.Clone(in.Reviewed)
	for len(in.Claims) > 0 {
		def := reviewTool(in.Claims...).Definition
		turn, sent, _ := in.pack(limits, def)
		plan.ModelCalls++
		plan.ToolCalls++
		if len(sent) == 0 {
			plan.Tokens += limits.Tokens
			break
		}
		plan.Tokens += agent.EstimateRequest(agent.Request{Messages: append(turn.System, turn.Question), Tools: []agent.Definition{def}, MaxOutput: limits.MaxOutput})
		for _, claim := range sent {
			in.includeReviewed(claim)
		}
		in.Claims = unsentClaims(in.Claims, sent)
	}
	return plan
}

func unsentClaims(claims, sent []reviewClaim) []reviewClaim {
	return slices.DeleteFunc(slices.Clone(claims), func(c reviewClaim) bool {
		return slices.ContainsFunc(sent, func(sc reviewClaim) bool { return sc.Index == c.Index })
	})
}
