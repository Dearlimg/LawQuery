package consultation

import (
	"context"
	"encoding/json"
	"errors"
	"net"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/officialweb"
)

const maxWebCalls = 2

func (s *runState) webTool() agent.Tool {
	schema, _ := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"subject", "region"},
		"properties": map[string]any{
			"subject": map[string]any{"enum": officialweb.Topics},
			"region":  map[string]any{"enum": officialweb.Regions},
		},
	})
	return agent.Tool{Definition: agent.Definition{Name: "web_search",
		Description: webDescription,
		Parameters:  schema}, Run: s.webSearch, Replayable: true}
}

func (s *runState) webSearch(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	var in struct{ Subject, Region string }
	if json.Unmarshal(args, &in) != nil || s.webCalls >= maxWebCalls {
		return nil, agent.Rejection{Code: status.InvalidArguments, Hint: "本轮联网次数已用完，按已有证据提交。"}
	}
	s.webCalls++
	step := s.currentActivity()
	if step != nil {
		step.Scope = in.Region + " · " + in.Subject
		s.publishActivity(*step)
	}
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
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			s.describe("联网查询超时")
		case err != nil && !errors.Is(err, officialweb.ErrNoPage):
			s.describe("联网查询暂不可用")
		default:
			s.describe("未获得可核对的官方网页")
		}
		return json.Marshal(map[string]string{"status": "unavailable", "hint": "未获得可核对的官方网页，不能推断费用、电话或办理要求。"})
	}
	for _, ref := range refs {
		if step != nil {
			step.Links = append(step.Links, PublicLink{Title: ref.Title, URL: ref.URL})
		}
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
