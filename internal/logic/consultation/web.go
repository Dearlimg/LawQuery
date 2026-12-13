package consultation

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"regexp"
	"strings"
	"time"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/officialweb"
)

const maxWebCalls = 2

var workLocation = regexp.MustCompile("上班|工作地|工作在|工作地点|务工|打工|用工地|劳动合同履行地|在.{2,8}工作")
var homeOnly = regexp.MustCompile("户籍|老家|籍贯|我是.{2,5}人")

func locationContext(current string, history []Turn) string {
	if homeOnly.MatchString(current) && !workLocation.MatchString(current) {
		return ""
	}
	if workLocation.MatchString(current) {
		return current
	}
	if len(history) > 0 && history[len(history)-1].Result.Route == RouteAgent {
		last := history[len(history)-1]
		if workLocation.MatchString(last.Message) {
			return current + " " + last.Message
		}
	}
	return current
}

func (s *runState) webTool() agent.Tool {
	schema, _ := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"subject", "region"},
		"properties": map[string]any{
			"subject": map[string]any{"enum": officialweb.Topics},
			"region":  map[string]any{"enum": officialweb.Regions},
		},
	})
	return agent.Tool{Definition: agent.Definition{Name: "web_search",
		Description: "实时查询政府、法院办事资料，结果由系统独立展示。全国规则选全国，地方事项仅用用户确认的办理地，籍贯不算。网页不能作快照法条引用。",
		Parameters:  schema}, Run: s.webSearch, Replayable: true}
}

func (s *runState) webSearch(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	var in struct{ Subject, Region string }
	if json.Unmarshal(args, &in) != nil || s.webCalls >= maxWebCalls {
		return nil, agent.Rejection{Code: status.InvalidArguments, Hint: "本轮联网次数已用完，按已有证据提交。"}
	}
	if in.Region != "全国" && !strings.Contains(s.regionContext, in.Region) {
		return nil, agent.Rejection{Code: status.InvalidArguments, Hint: "请先确认实际办理地，不得从户籍推断用工地。"}
	}
	s.webCalls++
	if s.emit != nil && s.emit.Enabled() {
		s.emit.Status("web_search", "正在查询官方网页 · "+in.Subject, StateRunning)
	}
	refs, err := s.web.Search(ctx, in.Subject, in.Region)
	if a := s.audit; a != nil && a.logger != nil {
		var network net.Error
		outcome := "ok"
		switch {
		case errors.Is(err, context.Canceled):
			outcome = "cancelled"
		case errors.Is(err, context.DeadlineExceeded):
			outcome = "timeout"
		case errors.As(err, &network):
			outcome = "network"
		case errors.Is(err, officialweb.ErrNoPage):
			outcome = "no_page"
		case err != nil:
			outcome = "provider_error"
		case len(refs) == 0:
			outcome = "empty"
		}
		a.logger.Info(
			"consultation web",
			"run_id", a.runID, "attempt", s.webCalls, "outcome", outcome, "result_count", len(refs),
		)
	}
	if err != nil || len(refs) == 0 {
		return json.Marshal(map[string]string{"status": "unavailable", "hint": "未获得可核对的官方网页，不能推断费用、电话或办理要求。"})
	}
	for _, ref := range refs {
		duplicate := false
		for _, prior := range s.links {
			if prior.URL == ref.URL && prior.Excerpt == ref.Excerpt {
				duplicate = true
				break
			}
		}
		if !duplicate {
			s.links = append(s.links, ref)
		}
	}
	// No third-party instructions or snippets are passed into the model.
	return json.Marshal(map[string]any{"status": "links_displayed", "subject": in.Subject, "count": len(refs),
		"hint": "页面已单列官方参考链接。只用审核证据回答法律结论，缺证事项填 gap。"})
}

// Supplement a missed national fee or timeline lookup without exposing case data.
// At most one fixed-page lookup, inside the original request deadline.
func (s *runState) completeReferences(ctx context.Context) []officialweb.Reference {
	if s.web == nil || s.webCalls != 0 || ctx.Err() != nil {
		return s.links
	}
	var subject string
	switch {
	case s.processingTime() && includes(s.question, "打官司", "一审"):
		subject = "一审普通程序审限"
		if includes(s.question, "简易") {
			subject = "一审简易程序审限"
		}
	case s.focus() == "费用" && includes(s.question, "支付令"):
		subject = "支付令申请费"
	default:
		return s.links
	}
	const supplementTimeout = 1500 * time.Millisecond
	ctx, cancel := context.WithTimeout(ctx, supplementTimeout)
	defer cancel()
	data, _ := json.Marshal(map[string]string{"subject": subject, "region": "全国"})
	_, _ = s.webSearch(ctx, data)
	return s.links
}
