package pipeline

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

type PipelineEventType string

const (
	PipelineEventStarted           PipelineEventType = "pipeline.started"
	PipelineEventStageChanged      PipelineEventType = "pipeline.stage_changed"
	PipelineEventPROpened          PipelineEventType = "pipeline.pr_opened"
	PipelineEventChecksCompleted   PipelineEventType = "pipeline.checks_completed"
	PipelineEventReviewVerdict     PipelineEventType = "pipeline.review_verdict"
	PipelineEventApprovalRequested PipelineEventType = "pipeline.approval_requested"
	PipelineEventApproved          PipelineEventType = "pipeline.approved"
	PipelineEventChangesRequested  PipelineEventType = "pipeline.changes_requested"
	PipelineEventPaused            PipelineEventType = "pipeline.paused"
	PipelineEventManualReview      PipelineEventType = "pipeline.manual_review"
	PipelineEventRecovered         PipelineEventType = "pipeline.recovered"
	PipelineEventCancelled         PipelineEventType = "pipeline.cancelled"
	PipelineEventFailed            PipelineEventType = "pipeline.failed"
	PipelineEventCompleted         PipelineEventType = "pipeline.completed"
	PipelineEventReleaseCandidate  PipelineEventType = "pipeline.release_candidate"
	PipelineEventReleaseApproved   PipelineEventType = "pipeline.release_approved"
	PipelineEventReleaseTagged     PipelineEventType = "pipeline.release_tagged"
	PipelineEventDeployStarted     PipelineEventType = "pipeline.deploy_started"
	PipelineEventDeployVerified    PipelineEventType = "pipeline.deploy_verified"
	PipelineEventReleaseRollback   PipelineEventType = "pipeline.release_rollback"
	PipelineEventReleaseEscalated  PipelineEventType = "pipeline.release_escalated"
)

type PipelineEvent struct {
	ID          string            `json:"id"`
	Type        PipelineEventType `json:"type"`
	Time        time.Time         `json:"time"`
	PipelineID  string            `json:"pipeline_id"`
	Repo        string            `json:"repo"`
	Issue       int               `json:"issue"`
	Status      string            `json:"status"`
	Stage       string            `json:"stage"`
	PRNumber    int               `json:"pr_number,omitempty"`
	PRURL       string            `json:"pr_url,omitempty"`
	Message     string            `json:"message,omitempty"`
	SlackThread SlackThreadRef    `json:"slack_thread,omitempty"`
}

type PipelineEventSink interface {
	EmitPipelineEvent(event PipelineEvent) error
}

var pipelineEventSink struct {
	mu   sync.RWMutex
	sink PipelineEventSink
}

func SetPipelineEventSink(sink PipelineEventSink) {
	pipelineEventSink.mu.Lock()
	defer pipelineEventSink.mu.Unlock()
	pipelineEventSink.sink = sink
}

func recordPipelineEvent(state *PipelineState, eventType PipelineEventType, message string, now time.Time) PipelineEvent {
	if now.IsZero() {
		now = time.Now()
	}
	event := PipelineEvent{
		ID:          fmt.Sprintf("event_%d", len(state.Events)+1),
		Type:        eventType,
		Time:        now,
		PipelineID:  state.ID,
		Repo:        state.Repo,
		Issue:       state.Issue,
		Status:      state.Status,
		Stage:       state.Stage,
		PRNumber:    state.PRNumber,
		PRURL:       state.PRURL,
		Message:     strings.TrimSpace(message),
		SlackThread: state.Slack,
	}
	state.Events = append(state.Events, event)
	emitConfiguredPipelineEvent(event)
	return event
}

func emitConfiguredPipelineEvent(event PipelineEvent) {
	pipelineEventSink.mu.RLock()
	sink := pipelineEventSink.sink
	pipelineEventSink.mu.RUnlock()
	if sink != nil {
		_ = sink.EmitPipelineEvent(event)
	}
}

func RenderPipelineSlackMessage(event PipelineEvent, state *PipelineState) string {
	subject := fmt.Sprintf("%s #%d", event.Repo, event.Issue)
	switch event.Type {
	case PipelineEventPROpened:
		return fmt.Sprintf("PR opened for %s: #%d %s", subject, event.PRNumber, event.PRURL)
	case PipelineEventChecksCompleted:
		if state != nil && state.Checks != nil {
			if state.Checks.Passed {
				return fmt.Sprintf("Checks passed for %s. Merge eligibility: %s", subject, renderMergeEligibility(state.MergeEligibility))
			}
			return fmt.Sprintf("Checks failed for %s: %s", subject, firstNonEmptyIntake(state.Checks.BlockingReason, "see pipeline status"))
		}
	case PipelineEventReviewVerdict:
		if state != nil && state.Review != nil {
			status := "changes requested"
			if state.Review.AllMet {
				status = "accepted"
			}
			return fmt.Sprintf("Review verdict for %s: %s. %s", subject, status, strings.TrimSpace(state.Review.Summary))
		}
	case PipelineEventApprovalRequested:
		return fmt.Sprintf("Approval requested for %s. Merge eligibility: %s", subject, renderMergeEligibility(state.MergeEligibility))
	case PipelineEventApproved:
		return fmt.Sprintf("Approved from Slack for %s. Merge eligibility: %s", subject, renderMergeEligibility(state.MergeEligibility))
	case PipelineEventChangesRequested:
		return fmt.Sprintf("Changes requested from Slack for %s.", subject)
	case PipelineEventPaused:
		return fmt.Sprintf("Pipeline paused for %s at %s.", subject, event.Stage)
	case PipelineEventManualReview:
		return fmt.Sprintf("Manual review required for %s: %s", subject, event.Message)
	case PipelineEventRecovered:
		return fmt.Sprintf("Manual recovery recorded for %s.", subject)
	case PipelineEventReleaseCandidate:
		if state != nil && state.Release != nil {
			return fmt.Sprintf("Release candidate for %s at %s is awaiting tag %s.", subject, state.Release.CommitSHA, firstNonEmptyIntake(state.Release.Tag, "calculation"))
		}
	case PipelineEventReleaseApproved:
		return fmt.Sprintf("Release approved for %s.", subject)
	case PipelineEventReleaseTagged:
		if state != nil && state.Release != nil {
			return fmt.Sprintf("Release tag pushed for %s: %s", subject, state.Release.Tag)
		}
	case PipelineEventDeployStarted:
		if state != nil && state.Release != nil && state.Release.Deployment != nil {
			return fmt.Sprintf("Deploy pipeline started for %s: %s", subject, state.Release.Deployment.ID)
		}
	case PipelineEventDeployVerified:
		if state != nil && state.Release != nil && state.Release.Deployment != nil {
			return fmt.Sprintf("Deploy verified for %s: %s", subject, state.Release.Deployment.ID)
		}
	case PipelineEventReleaseRollback:
		return fmt.Sprintf("Release rollback required for %s: %s", subject, event.Message)
	case PipelineEventReleaseEscalated:
		return fmt.Sprintf("Release escalated for %s: %s", subject, event.Message)
	case PipelineEventCancelled:
		return fmt.Sprintf("Pipeline cancelled for %s.", subject)
	case PipelineEventFailed:
		return fmt.Sprintf("Pipeline failed for %s at %s: %s", subject, event.Stage, event.Message)
	case PipelineEventCompleted:
		return fmt.Sprintf("Pipeline completed for %s. PR: %s", subject, event.PRURL)
	}
	if event.Message != "" {
		return event.Message
	}
	return fmt.Sprintf("%s: %s at %s", subject, event.Status, event.Stage)
}

func renderMergeEligibility(eligibility *PipelineMergeEligibility) string {
	if eligibility == nil {
		return "unknown"
	}
	if eligibility.Eligible {
		return "eligible"
	}
	return "not eligible (" + firstNonEmptyIntake(eligibility.Reason, "pending gates") + ")"
}

type SlackPipelineClient interface {
	PostPipelineReply(thread SlackThreadRef, text string) error
	UpdatePipelineParent(thread SlackThreadRef, text string) error
}

type SlackPipelineEventSink struct {
	Client SlackPipelineClient
	State  *PipelineState
}

func (s SlackPipelineEventSink) EmitPipelineEvent(event PipelineEvent) error {
	if s.Client == nil {
		return nil
	}
	thread := event.SlackThread
	if thread.ThreadTS == "" && s.State != nil {
		thread = s.State.Slack
	}
	if thread.ChannelID == "" || firstNonEmptyIntake(thread.ThreadTS, thread.ParentTS) == "" {
		return nil
	}
	return s.Client.PostPipelineReply(thread, RenderPipelineSlackMessage(event, s.State))
}
