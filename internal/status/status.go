// Package status defines application, consultation, and agent protocol codes.
package status

import "errors"

var ErrQuotaExhausted = errors.New("quota exhausted")

const QuotaExhausted Code = "quota_exhausted"

type Code string

const (
	OK                  Code = "ok"
	Created             Code = "created"
	Degraded            Code = "degraded"
	Unavailable         Code = "unavailable"
	BadRequest          Code = "bad_request"
	PayloadTooLarge     Code = "payload_too_large"
	UnsupportedMedia    Code = "unsupported_media_type"
	Forbidden           Code = "forbidden"
	NotFound            Code = "not_found"
	MethodNotAllowed    Code = "method_not_allowed"
	IdempotencyConflict Code = "idempotency_conflict"
	RunInProgress       Code = "run_in_progress"
	RateLimited         Code = "rate_limited"
	CancelRequested     Code = "cancel_requested"
	InternalError       Code = "internal_error"
	ModelUnavailable    Code = "model_unavailable"
	CorpusUnavailable   Code = "corpus_unavailable"
	ConsultationTimeout Code = "consultation_timeout"

	Guidance             Code = "guidance"
	Answered             Code = "answered"
	NeedsClarification   Code = "needs_clarification"
	OutOfScope           Code = "out_of_scope"
	InsufficientEvidence Code = "insufficient_evidence"
	NeedsReview          Code = "needs_review"
	SourceLookup         Code = "source_lookup"
	RetrievalOnly        Code = "retrieval_only"
	ServiceUnavailable   Code = "service_unavailable"
	Cancelled            Code = "cancelled"

	Completed           Code = "completed"
	Timeout             Code = "timeout"
	UserCancelled       Code = "user_cancelled"
	TokenBudget         Code = "token_budget"
	ToolBudget          Code = "tool_budget"
	ModelBudget         Code = "model_budget"
	ModelError          Code = "model_error"
	InvalidModelOutput  Code = "invalid_model_output"
	TerminalMustBeAlone Code = "terminal_must_be_alone"
	ToolCorrectionLimit Code = "tool_correction_limit"
	TerminalRejected    Code = "terminal_rejected"
	UnknownTool         Code = "unknown_tool"
	ToolUnavailable     Code = "tool_unavailable"
	InvalidArguments    Code = "invalid_arguments"
	InvalidCitation     Code = "invalid_citation"
	ToolFailed          Code = "tool_failed"
)
