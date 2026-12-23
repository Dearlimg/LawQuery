package consultation

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/officialweb"
)

type Corpus interface {
	Active(context.Context) (corpus.Snapshot, error)
	Find(context.Context, corpus.Snapshot, corpus.Query) ([]corpus.Citation, error)
}

type Issue struct {
	notice      bool        // Trusted fallback text, never set by model JSON.
	Topic       string      `json:"topic,omitempty"`
	Status      status.Code `json:"status"`
	Text        string      `json:"text"`
	CitationIDs []string    `json:"citation_ids"`
	WebIDs      []string    `json:"web_ids,omitempty"`
}

type Result struct {
	note             string
	MemorySuggestion *MemorySuggestion       `json:"memory_suggestion,omitempty"`
	Process          *Process                `json:"process,omitempty"`
	WebReferences    []officialweb.Reference `json:"web_references,omitempty"`
	// SafetyNotice is retained only for replay of older results.
	SafetyNotice   string            `json:"safety_notice,omitempty"`
	RunID          string            `json:"run_id"`
	ConversationID string            `json:"conversation_id"`
	Route          Route             `json:"route"`
	Status         status.Code       `json:"status"`
	StopReason     status.Code       `json:"stop_reason,omitempty"`
	VerifiedOn     *string           `json:"verified_on"`
	SnapshotID     *string           `json:"corpus_release_id"`
	Issues         []Issue           `json:"issues"`
	Citations      []corpus.Citation `json:"citations"`
}

func (r Result) AsCancelled() Result {
	r.MemorySuggestion = nil
	r.StopReason = status.UserCancelled
	return issue(r, status.Cancelled, "本轮咨询已停止。")
}

type Turn struct {
	MessageID string `json:"message_id,omitempty"`
	Message   string `json:"message"`
	Result    Result `json:"result"`
}

type Fact struct {
	Note      string `json:"note,omitempty"`
	MessageID string `json:"message_id"`
	Text      string `json:"text"`
}

type PreparedRun struct {
	ID          string
	Snapshot    corpus.Snapshot
	PinError    error
	Pinned      bool
	Facts       []Fact
	SignedIn    bool
	Preferences []Preference
}

type preparedRunKey struct{}

func WithPreparedRun(ctx context.Context, run PreparedRun) context.Context {
	return context.WithValue(ctx, preparedRunKey{}, run)
}

type Progress string

const (
	ProgressAccepted  Progress = "accepted"
	ProgressSearching Progress = "searching"
	ProgressChecking  Progress = "checking"
	ProgressDrafting  Progress = "drafting"
)

// progressText 是状态行的可读文案，前端 status part 直接展示。
var progressText = map[Progress]string{
	ProgressAccepted:  "已接收请求",
	ProgressSearching: "正在检索审核资料",
	ProgressChecking:  "正在查阅引用原文",
	ProgressDrafting:  "正在整理答复",
}

type Service struct {
	reviewEnabled bool
	web           webClient
	model         agent.Model
	corpus        Corpus
	limits        agent.Limits
	logger        *slog.Logger
}

// WithApplicabilityReview reserves a separate verification step inside this run's
// shared deadline, model call, tool and token limits.
func (s *Service) WithApplicabilityReview() *Service {
	s.reviewEnabled = true
	return s
}

// WithWeb enables searches for public service information at initialization.
func (s *Service) WithWeb(client webClient) *Service { s.web = client; return s }

func New(model agent.Model, source Corpus, limits agent.Limits, logger *slog.Logger) *Service {
	return &Service{model: model, corpus: source, limits: limits, logger: logger}
}

func (s *Service) Run(ctx context.Context, input Input, history []Turn) (Result, status.Code) {
	return s.run(ctx, input, history, nil, nil)
}

// RunWithProgress 保留旧接口：progress 回调序列与改造前完全一致，
// 既有测试（searching / checking / drafting）不受流式改造影响。
func (s *Service) RunWithProgress(ctx context.Context, input Input, history []Turn, progress func(Progress)) (Result, status.Code) {
	return s.run(ctx, input, history, progress, nil)
}

// RunWithEvents 是流式入口：Agent 执行过程中的每个增量经 emitter 实时发出。
// 模型不支持流式时自动降级为事后分片，功能语义与 Run 一致。
func (s *Service) RunWithEvents(ctx context.Context, input Input, history []Turn, emit *Emitter) (Result, status.Code) {
	return s.run(ctx, input, history, nil, emit)
}

func (s *Service) Pin(ctx context.Context) (corpus.Snapshot, error) {
	if s.corpus == nil {
		return corpus.Snapshot{}, corpus.ErrNoSnapshot
	}
	return s.corpus.Active(ctx)
}

const reviewReserve = 12000

func (s *Service) run(ctx context.Context, input Input, history []Turn, progress func(Progress), emit *Emitter) (result Result, code status.Code) {
	if progress == nil {
		progress = func(Progress) {}
	}
	input, valid := input.Normalize()
	result = Result{RunID: rand.Text(), Route: input.Mode, Issues: []Issue{}, Citations: []corpus.Citation{}}
	var tokens int
	var bridge *streamBridge
	defer func() {
		if emit == nil || !emit.Enabled() {
			return
		}
		if bridge == nil || !bridge.matchesResult(result) {
			if bridge != nil {
				bridge.discardPreview()
			}
			EmitFallbackAnswer(emit, result)
		}
		EmitResult(emit, result, code, tokens, false)
	}()
	prepared, _ := ctx.Value(preparedRunKey{}).(PreparedRun)
	if prepared.ID != "" {
		result.RunID = prepared.ID
	}
	if emit != nil {
		emit.SetRunID(result.RunID)
	}
	if !valid {
		return result, status.BadRequest
	}
	input = input.Redacted()
	history = slices.DeleteFunc(slices.Clone(history), func(t Turn) bool { return t.Result.Status == status.Cancelled })
	question, prior := input.Message, history
	matter := buildMatter(question, prior)

	ctx, cancel := context.WithTimeout(ctx, s.limits.Timeout)
	defer cancel()
	if input.Mode == RouteAgent && s.model == nil {
		return issue(result, status.ServiceUnavailable, "模型暂未配置。可以切换到查原文。"), status.ModelUnavailable
	}
	if s.corpus == nil {
		return issue(result, status.ServiceUnavailable, "证据库暂不可用。"), status.CorpusUnavailable
	}
	emitStatus := func(stage Progress) {
		progress(stage)
		if emit != nil && emit.Enabled() {
			emit.Status(string(stage), progressText[stage], StateRunning)
		}
	}
	emitStatus(ProgressSearching)
	snapshot, err := prepared.Snapshot, prepared.PinError
	if !prepared.Pinned {
		snapshot, err = s.Pin(ctx)
	}
	if ctx.Err() != nil {
		return stopped(result, ctx.Err())
	}
	if errors.Is(err, corpus.ErrNoSnapshot) {
		return issue(result, status.ServiceUnavailable, "还没有已发布的审核语料。"), status.CorpusUnavailable
	}
	if err != nil {
		return issue(result, status.ServiceUnavailable, "查询证据库时遇到问题，请稍后重试。"), status.CorpusUnavailable
	}
	result.SnapshotID, result.VerifiedOn = &snapshot.ID, &snapshot.VerifiedOn
	if input.Mode == RouteSource {
		return s.lookup(ctx, input, result, snapshot)
	}

	state := newRunState(s.corpus, snapshot, emit)
	started := time.Now()
	defer func() {
		if len(state.process.Steps) > 0 && result.StopReason != status.UserCancelled {
			state.process.DurationMS = time.Since(started).Milliseconds()
			result.Process = &state.process
		}
	}()
	state.audit = &validationAudit{logger: s.logger, runID: result.RunID, phase: "draft"}
	defer func() { state.audit.finish(result, len(state.byID)) }()
	state.question = question
	state.signedIn = prepared.SignedIn

	state.web = s.web
	if s.reviewEnabled {
		state.feedback = &answerFeedback{service: s, state: state, matter: matter, denied: map[string]judgment{}}
	}
	calculationFacts := currentCalculationFacts(question)
	for _, fact := range calculationFacts {
		state.mathFacts[fact.ID] = fact
	}
	tools := state.tools()
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	hooks := &turnHooks{}
	hooks.useCorrections(tools, stop)
	hooks.useBudget(tools, s.limits)
	runner, err := agent.New(hooks.wrap(s.model), tools, s.limits)
	if err != nil {
		if s.logger != nil {
			s.logger.Error("invalid agent configuration", "run_id", result.RunID, "error_type", "tool_schema")
		}
		return issue(result, status.ServiceUnavailable, "咨询服务暂不可用。"), status.InternalError
	}
	logEvent := s.observe(result.RunID, "draft")

	// 流式能力是可选的：模型实现了 StreamingModel 才走 RunStream，
	// 否则退回 Complete，结果就绪后由 EmitFallbackAnswer 事后分片。
	useStream := emit != nil && emit.Enabled()
	if _, supports := s.model.(agent.StreamingModel); !supports {
		useStream = false
	}
	if useStream {
		bridge = newStreamBridge(emit)
		emit.Start(StreamModeLive, false)
	} else if emit != nil && emit.Enabled() {
		emit.Start(StreamModeDegraded, false)
	}

	stage := ProgressSearching
	turn := modelTurn(question, prior, prepared.Facts, calculationFacts)
	matter.bind(&turn)
	if prepared.SignedIn {
		bindPreferences(&turn, prepared.Preferences)
	}
	if state.feedback != nil {
		if _, hasCases := s.corpus.(caseLibrary); hasCases || s.web != nil {
			turn.System[0].Content += "\n" + researchPrompt
		}
		state.feedback.history = reviewHistory(turn.History)
		turn.System[0].Content += "\n" + revisionPrompt
		hooks.limitAnswers(state.feedback, stop)
		hooks.reserves = append(hooks.reserves, state.feedback.reserve)
	}
	turn.Reserve = hooks.reserve
	hooks.events = append(hooks.events, func(event agent.Event) {
		if event.Kind == agent.EventFinish && hooks.reason != "" && ctx.Err() == nil {
			event.Code = hooks.reason
		}
		if event.Kind == agent.EventTool && event.Code == status.InvalidArguments && event.ValidationRule == "" && (event.Tool == submitAnswer || event.Tool == "review_answer") {
			event.ValidationRule = state.answerRule
		}
		logEvent(event)
		state.observeActivity(event)
		if bridge != nil {
			bridge.onEvent(event)
		}
		if event.Kind != agent.EventTool || event.Code != status.OK {
			return
		}
		switch {
		case (event.Tool == searchStatutes || event.Tool == lookupStatute) && stage == ProgressSearching:
			stage = ProgressChecking
			emitStatus(stage)
		case event.Tool == getEvidence && stage != ProgressDrafting:
			stage = ProgressDrafting
			emitStatus(stage)
		}
	})
	var onChunk func(agent.Chunk)
	if bridge != nil {
		onChunk = bridge.onChunk
	}
	run := runner.RunTurn(runCtx, turn, hooks.observe, onChunk)
	tokens = run.Tokens
	if hooks.reason != "" && ctx.Err() == nil {
		run.StopReason = hooks.reason
	}
	if run.StopReason == status.ToolCorrectionLimit && ctx.Err() == nil && (state.feedback == nil || len(state.feedback.fallback) == 0) {
		result.StopReason = status.ToolCorrectionLimit
		return issue(result, status.NeedsReview, "工具参数多次校验失败，本轮已停止。请交由人工核对。"), status.OK
	}
	result.StopReason = run.StopReason

	var answer submittedAnswer
	switch {
	case run.StopReason == status.Completed:
		if err := json.Unmarshal(run.Answer, &answer); err != nil || len(answer.Issues) == 0 {
			return issue(result, status.ServiceUnavailable, "咨询服务暂不可用。"), status.InternalError
		}
		result.note = answer.Note
	case run.StopReason == status.UserCancelled:
		return result.AsCancelled(), status.OK
	case s.reviewEnabled:
		answer.Issues = state.feedback.fallback
		if len(state.partial) > 0 && (budgetStop(run.StopReason) || run.StopReason == status.TerminalRejected) {
			// A malformed final submission can still contain independent, valid
			// steps. Only show them after review within the original budget.
			data := state.reviewData(matter, state.partial)
			state.beginActivity("review_answer")
			reviewStarted := time.Now()
			checked, usage := state.feedback.verify(ctx, data, run)
			tokens += usage.Tokens
			reviewCode := usage.StopReason
			if reviewCode == status.Completed {
				rejected := data.apply(state.partial, checked)
				state.reviewSummary(len(data.Claims), len(rejected))
				reviewCode = status.OK
				answer.Issues = state.partial
			}
			state.endActivity(agent.Event{Code: reviewCode, Duration: time.Since(reviewStarted)})
		}
	case budgetStop(run.StopReason) || run.StopReason == status.TerminalRejected:
		answer.Issues = state.partial
	}
	if ctx.Err() != nil {
		return stopped(result, ctx.Err())
	}
	if len(answer.Issues) > 0 {
		result.Issues, result.Citations = answer.Issues, state.cited(answer.Issues)
		result.WebReferences = state.citedPages(answer.Issues)
		if ctx.Err() != nil {
			return stopped(result, ctx.Err())
		}
		result.Status = overallStatus(answer.Issues)
		if prepared.SignedIn {
			result.MemorySuggestion = checkedSuggestion(question, answer.MemorySuggestion, prepared.Preferences)
		}
		return result, status.OK
	}
	result.Citations = state.evidence()
	if len(result.Citations) > 0 {
		return issue(result, status.RetrievalOnly, incompleteMessage(run.StopReason)), status.OK
	}
	switch run.StopReason {
	case status.QuotaExhausted:
		result.Status = status.ServiceUnavailable
		return result, status.QuotaExhausted
	case status.Timeout:
		return issue(result, status.ServiceUnavailable, "本轮咨询超时，请缩小问题范围后重试。"), status.ConsultationTimeout
	case status.ModelError, status.InvalidModelOutput:
		return issue(result, status.ServiceUnavailable, "模型暂时无法完成本轮咨询，请重试。"), status.ModelUnavailable
	case status.TokenBudget, status.ModelBudget, status.ToolBudget, status.TerminalRejected:
		return issue(result, status.ServiceUnavailable, incompleteMessage(run.StopReason)), status.OK
	default:
		return issue(result, status.InsufficientEvidence, mixedNotice), status.OK
	}
}

func incompleteMessage(reason status.Code) string {
	switch reason {
	case status.InvalidModelOutput:
		return "已找到资料，但未能核对答复与原文。请重试。"
	case status.Timeout:
		return "已找到资料，但核对超时。请重试。"
	case status.TokenBudget, status.ModelBudget, status.ToolBudget:
		return "本轮达到处理上限，未能完成核对。可以重试，或先问最急的一件事。"
	case status.TerminalRejected:
		return "本轮答复未通过校验，暂时无法确认结论。请重试。"
	default:
		return "已找到资料，但答复生成中断。请重试。"
	}
}

func (s *Service) lookup(ctx context.Context, input Input, result Result, snapshot corpus.Snapshot) (Result, status.Code) {
	if input.ApplicableDate != "" && input.ApplicableDate > snapshot.VerifiedOn {
		return issue(result, status.NeedsReview, "指定日期超过资料核验范围，需要进一步核对。"), status.OK
	}
	found, err := s.corpus.Find(ctx, snapshot, corpus.Query{
		StatuteName: input.StatuteName, Article: input.Article, ApplicableDate: input.ApplicableDate,
	})
	if ctx.Err() != nil {
		return stopped(result, ctx.Err())
	}
	switch {
	case errors.Is(err, corpus.ErrAmbiguousSource):
		return issue(result, status.NeedsClarification, "存在多个适用来源或版本。请补充具体法规名称和适用日期。"), status.OK
	case err != nil:
		return issue(result, status.ServiceUnavailable, "暂无可用的原文查询服务。"), status.CorpusUnavailable
	case len(found) == 0:
		return issue(result, status.InsufficientEvidence, "在已发布资料中未查到符合条件的条文。"), status.OK
	}

	result.Citations = found
	return issue(result, status.SourceLookup, "已找到匹配的审核条文，点击来源卡片查看原文。"), status.OK
}

func issue(result Result, state status.Code, text string) Result {
	ids := make([]string, 0, len(result.Citations))
	for _, citation := range result.Citations {
		ids = append(ids, citation.ID)
	}
	result.Status = state
	result.Issues = []Issue{{Status: state, Text: text, CitationIDs: ids}}
	return result
}

func stopped(result Result, err error) (Result, status.Code) {
	if errors.Is(err, context.DeadlineExceeded) {
		result.StopReason = status.Timeout
		return issue(result, status.ServiceUnavailable, "本轮咨询超时。"), status.ConsultationTimeout
	}
	return result.AsCancelled(), status.OK
}

func overallStatus(issues []Issue) status.Code {
	for _, item := range issues {
		if item.Status == status.Answered {
			return status.Answered
		}
	}
	return issues[0].Status
}

func (s *Service) observe(runID, phase string) func(agent.Event) {
	if s.logger == nil {
		return func(agent.Event) {}
	}
	return func(event agent.Event) {
		tool := event.Tool
		if event.Code == status.UnknownTool || event.Kind != agent.EventTool {
			tool = ""
		}
		s.logger.Info("consultation agent", "run_id", runID, "phase", phase, "stage", event.Kind, "tool", tool, "code", event.Code,
			"duration_ms", event.Duration.Milliseconds(), "tokens", event.Tokens, "validation_rule", event.ValidationRule)
	}
}
