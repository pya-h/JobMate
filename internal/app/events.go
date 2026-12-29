package app

import (
	"context"
	"time"
)

type EventKind string

const (
	EventProgress          EventKind = "progress"
	EventWarning           EventKind = "warning"
	EventProviderQuota     EventKind = "provider_quota"
	EventQuestionQueued    EventKind = "question_queued"
	EventApprovalRequested EventKind = "approval_requested"
	EventJobCompleted      EventKind = "job_completed"
	EventRunSummary        EventKind = "run_summary"
	EventAgentStart        EventKind = "agent_start"
	EventAgentThinking     EventKind = "agent_thinking"
	EventAgentDelta        EventKind = "agent_delta"
	EventAgentDone         EventKind = "agent_done"
	EventAgentError        EventKind = "agent_error"
	EventAgentConfig       EventKind = "agent_config"
)

type Event struct {
	Kind      EventKind      `json:"kind"`
	Stage     string         `json:"stage,omitempty"`
	Message   string         `json:"message"`
	UserSlug  string         `json:"user_slug,omitempty"`
	Timestamp time.Time      `json:"timestamp"`
	Data      map[string]any `json:"data,omitempty"`
}

type EventSink interface {
	Emit(event Event)
}

type NopEventSink struct{}

func (NopEventSink) Emit(Event) {}

type QuestionPrompt struct {
	ID       string
	Question string
	Context  string
	Options  []string
}

type ApprovalRequest struct {
	Slug    string
	Company string
	Role    string
	Summary string
}

// Interactor decouples core workflows from stdin/stdout so CLI prompts,
// unattended queues, and server SSE flows share identical pipeline logic.
type Interactor interface {
	AskQuestion(ctx context.Context, prompt QuestionPrompt) (string, bool, error)
	RequestApproval(ctx context.Context, req ApprovalRequest) (bool, bool, error)
}

type NonInteractiveInteractor struct{}

func (NonInteractiveInteractor) AskQuestion(context.Context, QuestionPrompt) (string, bool, error) {
	return "", false, nil
}

func (NonInteractiveInteractor) RequestApproval(context.Context, ApprovalRequest) (bool, bool, error) {
	return false, false, nil
}
