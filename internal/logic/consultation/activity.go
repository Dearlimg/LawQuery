package consultation

import (
	"strconv"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

// Process is the public, replayable view of a run. Never copy model text,
// raw tool payloads, tool call IDs or reasoning into it. Search terms stay live-only.
type Process struct {
	DurationMS int64      `json:"duration_ms"`
	Steps      []Activity `json:"steps"`
}

type Activity struct {
	Index      int          `json:"index"`
	Kind       string       `json:"kind"`
	State      string       `json:"state"`
	DurationMS int64        `json:"duration_ms"`
	Summary    string       `json:"summary,omitempty"`
	Network    *bool        `json:"network,omitempty"`
	Scope      string       `json:"scope,omitempty"`
	Hits       []Hit        `json:"hits,omitempty"`
	Links      []PublicLink `json:"links,omitempty"`
}

type PublicLink struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// The main runner executes even batched calls serially. The verifier runs
// inside the submitting tool and reports aggregate checks, never its prompts.
func (s *runState) observeActivity(event agent.Event) {
	switch event.Kind {
	case agent.EventModelStart:
		s.beginActivity("model")
	case agent.EventToolStart:
		switch event.Tool {
		case searchStatutes, searchCases, openPage, getEvidence, calculateValues, "web_search", lookupStatute, listStatutes, "review_answer", submitAnswer:
			s.beginActivity(event.Tool)
		default:
			s.beginActivity("tool")
		}
	case agent.EventModel, agent.EventTool:
		s.endActivity(event)
	}
}

func (s *runState) beginActivity(kind string) {
	step := Activity{Index: len(s.process.Steps), Kind: kind, State: StateRunning}
	s.process.Steps = append(s.process.Steps, step)
	s.publishActivity(step)
}

func (s *runState) currentActivity() *Activity {
	steps := s.process.Steps
	if len(steps) == 0 || steps[len(steps)-1].State != StateRunning {
		return nil
	}
	return &steps[len(steps)-1]
}

func (s *runState) describe(summary string) {
	if step := s.currentActivity(); step != nil {
		step.Summary = summary
	}
}

func (s *runState) publishActivity(step Activity) {
	if s.emit != nil && s.emit.Enabled() {
		// A stream log can retain the frame until after the step has finished.
		s.emit.Emit(Part{Type: PartActivity, Activity: &step})
	}
}

func (s *runState) endActivity(event agent.Event) {
	step := s.currentActivity()
	if step == nil {
		return
	}
	step.DurationMS = event.Duration.Milliseconds()
	switch event.Code {
	case status.OK:
		step.State = StateDone
		if (step.Kind == "web_search" || step.Kind == openPage) && len(step.Links) == 0 {
			step.State = "unavailable"
		}
	case status.NeedsReview:
		step.State = "revision"
	case status.UserCancelled:
		step.State = StateStopped
	default:
		step.State = StateFailed
		step.Hits, step.Links = []Hit{}, []PublicLink{}
		step.Summary = activityError(event)
	}
	s.publishActivity(*step)
}

func activityError(event agent.Event) string {
	if answerLengthError(event) {
		return answerLengthMessage()
	}
	switch event.ValidationRule {
	case answerCountRule:
		return answerCountMessage()
	case "missing_issue_id":
		return "修订稿遗漏了原有事项"
	case "duplicate_issue_id":
		return "答复中存在重复的事项编号"
	case "web_status", "unread_web_id", "invalid_case_id":
		return "网页或案例引用与答复不匹配"
	case "invalid_issue_text":
		return "答复段落为空或内容无效"
	case "invalid_calculation_id":
		return "计算结果与答复事项不匹配"
	case "preview_repeated":
		return "答复已预审，不能重复预审"
	}
	switch event.Code {
	case status.ToolUnavailable:
		return "本次未开放该工具"
	case status.InvalidCitation:
		return "引用未通过校验"
	case status.InvalidArguments, status.TerminalMustBeAlone, status.InvalidModelOutput:
		return "输出格式未通过校验"
	case status.Timeout:
		return "处理超时"
	case status.CorpusUnavailable:
		return "资料库暂不可用"
	case status.ModelError:
		return "模型请求失败"
	case status.ModelBudget, status.TokenBudget, status.ToolBudget, status.QuotaExhausted:
		return "已达处理上限"
	default:
		return "未能完成"
	}
}

func (s *runState) reviewSummary(total, rejected int) {
	if total == 0 {
		return
	}
	if rejected > 0 {
		if s.feedback != nil && s.feedback.attempts+1 >= maxAnswerAttempts {
			s.describe(strconv.Itoa(total-rejected) + " 段通过复核，" + strconv.Itoa(rejected) + " 段未通过复核")
			return
		}
		if rejected == total {
			s.describe(strconv.Itoa(total) + " 段需要修订")
			return
		}
		s.describe(strconv.Itoa(total) + " 段中有 " + strconv.Itoa(rejected) + " 段需要修订")
		return
	}
	s.describe(strconv.Itoa(total) + " 段通过复核")
}
