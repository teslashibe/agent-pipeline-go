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
	stage := firstNonEmptyIntake(event.Stage, "work")
	iteration := ""
	if state != nil && state.Iteration > 0 {
		iteration = fmt.Sprintf(" Pass %d.", state.Iteration)
	}
	switch event.Type {
	case PipelineEventStarted, PipelineEventStageChanged:
		return fmt.Sprintf("%s: %s moved to %s.%s Completed: %s. Next: %s. User action: %s.",
			pipelinePersonaName(event, state), subject, stage, iteration, completedForStage(stage), nextForStage(stage), userActionForStage(stage, state))
	case PipelineEventPROpened:
		return fmt.Sprintf("Review Cat: %s has a PR ready for review: #%d %s. Completed: implementation branch opened. Next: review and checks. User action: review when ready.", subject, event.PRNumber, event.PRURL)
	case PipelineEventChecksCompleted:
		if state != nil && state.Checks != nil {
			if state.Checks.Passed {
				return fmt.Sprintf("Review Cat: checks passed for %s. Completed: automated checks. Next: merge eligibility is %s. User action: approve if the PR is ready.", subject, renderMergeEligibility(state.MergeEligibility))
			}
			return fmt.Sprintf("Review Cat: checks need attention for %s. Completed: check run. Next: fix the blocker. User action: %s.", subject, firstNonEmptyIntake(state.Checks.BlockingReason, "see the PR checks"))
		}
	case PipelineEventReviewVerdict:
		if state != nil && state.Review != nil {
			status := "changes requested"
			if state.Review.AllMet {
				status = "accepted"
			}
			return fmt.Sprintf("Review Cat: review %s for %s.%s Completed: review pass. Next: %s. User action: %s. %s", status, subject, iteration, reviewNext(state), reviewUserAction(state), strings.TrimSpace(state.Review.Summary))
		}
	case PipelineEventApprovalRequested:
		return fmt.Sprintf("Review Cat: approval is needed for %s. Completed: review gates. Next: merge eligibility is %s. User action: approve or request changes.", subject, renderMergeEligibility(state.MergeEligibility))
	case PipelineEventApproved:
		return fmt.Sprintf("Review Cat: %s was approved from Slack. Completed: human approval. Next: release or merge handoff. User action: none right now.", subject)
	case PipelineEventChangesRequested:
		return fmt.Sprintf("Review Cat: changes were requested for %s. Completed: review decision. Next: Pipeline Cat will move through a fix pass. User action: none right now.", subject)
	case PipelineEventPaused:
		return fmt.Sprintf("Supervisor Cat: %s is paused at %s. Completed: pause request. Next: wait for resume or recovery. User action: resume when ready.", subject, stage)
	case PipelineEventManualReview:
		return fmt.Sprintf("Supervisor Cat: manual review is needed for %s. Completed: safety check. Next: review the blocker. User action: %s.", subject, firstNonEmptyIntake(event.Message, "inspect the run"))
	case PipelineEventRecovered:
		return fmt.Sprintf("Supervisor Cat: recovery was recorded for %s. Completed: recovery note. Next: resume the pipeline when ready. User action: none right now.", subject)
	case PipelineEventReleaseCandidate:
		if state != nil && state.Release != nil {
			return fmt.Sprintf("Release Cat: %s has a release candidate at %s. Completed: merge readiness. Next: tag %s. User action: approve release if required.", subject, state.Release.CommitSHA, firstNonEmptyIntake(state.Release.Tag, "calculation"))
		}
	case PipelineEventReleaseApproved:
		return fmt.Sprintf("Release Cat: release approved for %s. Completed: release approval. Next: tag and deploy. User action: none right now.", subject)
	case PipelineEventReleaseTagged:
		if state != nil && state.Release != nil {
			return fmt.Sprintf("Release Cat: release tag pushed for %s: %s. Completed: tagging. Next: deploy verification. User action: none right now.", subject, state.Release.Tag)
		}
	case PipelineEventDeployStarted:
		if state != nil && state.Release != nil && state.Release.Deployment != nil {
			return fmt.Sprintf("Platform Cat: deploy started for %s. Completed: release tag. Next: verify deployment %s. User action: none right now.", subject, state.Release.Deployment.ID)
		}
	case PipelineEventDeployVerified:
		if state != nil && state.Release != nil && state.Release.Deployment != nil {
			return fmt.Sprintf("Platform Cat: deploy verified for %s. Completed: deployment %s. Next: close out the issue. User action: none right now.", subject, state.Release.Deployment.ID)
		}
	case PipelineEventReleaseRollback:
		return fmt.Sprintf("Release Cat: rollback is required for %s. Completed: deploy verification. Next: rollback or escalation. User action: %s.", subject, firstNonEmptyIntake(event.Message, "confirm rollback"))
	case PipelineEventReleaseEscalated:
		return fmt.Sprintf("Release Cat: release escalated for %s. Completed: release check. Next: maintainer decision. User action: %s.", subject, firstNonEmptyIntake(event.Message, "review escalation"))
	case PipelineEventCancelled:
		return fmt.Sprintf("Supervisor Cat: %s was cancelled. Completed: cancellation. Next: no further pipeline work. User action: none right now.", subject)
	case PipelineEventFailed:
		return fmt.Sprintf("Supervisor Cat: %s is blocked at %s. Completed: failure capture. Next: recovery triage. User action: %s.", subject, stage, firstNonEmptyIntake(event.Message, "review the blocker"))
	case PipelineEventCompleted:
		return fmt.Sprintf("Pipeline Cat: %s is complete. Completed: pipeline run. Next: release or archive as appropriate. User action: none right now. PR: %s", subject, event.PRURL)
	}
	if event.Message != "" {
		return fmt.Sprintf("%s: %s. Completed: %s. Next: %s. User action: %s.", pipelinePersonaName(event, state), event.Message, completedForStage(stage), nextForStage(stage), userActionForStage(stage, state))
	}
	return fmt.Sprintf("%s: %s is %s at %s. Completed: %s. Next: %s. User action: %s.", pipelinePersonaName(event, state), subject, event.Status, stage, completedForStage(stage), nextForStage(stage), userActionForStage(stage, state))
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

type SlackPersonaPipelineClient interface {
	PostPersonaPipelineReply(thread SlackThreadRef, text string, identity SlackPresentationIdentity) error
}

type SlackPipelineEventSink struct {
	Client       SlackPipelineClient
	State        *PipelineState
	Presentation SlackPresentationConfig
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
	signature := pipelineSlackTransitionSignature(event, s.State)
	if s.State != nil {
		if s.State.SlackTransitions == nil {
			s.State.SlackTransitions = map[string]string{}
		}
		key := string(event.Type)
		if s.State.SlackTransitions[key] == signature {
			return nil
		}
		s.State.SlackTransitions[key] = signature
	}
	text := RenderPipelineSlackMessage(event, s.State)
	identity := s.Presentation.Identity(pipelinePersonaRole(event, s.State))
	if client, ok := s.Client.(SlackPersonaPipelineClient); ok {
		return client.PostPersonaPipelineReply(thread, text, identity)
	}
	return s.Client.PostPipelineReply(thread, text)
}

func pipelineSlackTransitionSignature(event PipelineEvent, state *PipelineState) string {
	iteration := 0
	verdict := ""
	if state != nil {
		iteration = state.Iteration
		if state.Review != nil {
			verdict = fmt.Sprintf("%t:%s", state.Review.AllMet, state.Review.Summary)
		}
	}
	return fmt.Sprintf("%s|%s|%s|%d|%d|%s|%s|%s", event.Type, event.Status, event.Stage, iteration, event.PRNumber, event.PRURL, verdict, event.Message)
}

func pipelinePersonaRole(event PipelineEvent, state *PipelineState) string {
	stage := strings.ToLower(firstNonEmptyIntake(event.Stage, ""))
	switch event.Type {
	case PipelineEventReviewVerdict, PipelineEventChecksCompleted, PipelineEventApprovalRequested, PipelineEventApproved, PipelineEventChangesRequested, PipelineEventPROpened:
		return IntakeRoleReviewAgent
	case PipelineEventReleaseCandidate, PipelineEventReleaseApproved, PipelineEventReleaseTagged, PipelineEventReleaseRollback, PipelineEventReleaseEscalated:
		return IntakeRoleReleaseAgent
	case PipelineEventDeployStarted, PipelineEventDeployVerified:
		return IntakeRolePlatformAgent
	case PipelineEventPaused, PipelineEventManualReview, PipelineEventRecovered, PipelineEventCancelled, PipelineEventFailed:
		return IntakeRoleSupervisor
	}
	if strings.Contains(stage, "review") || strings.Contains(stage, "fix") || strings.Contains(stage, "pr") {
		return IntakeRoleReviewAgent
	}
	if strings.Contains(stage, "release") || strings.Contains(stage, "tag") {
		return IntakeRoleReleaseAgent
	}
	if strings.Contains(stage, "deploy") || strings.Contains(stage, "runtime") {
		return IntakeRolePlatformAgent
	}
	if state != nil && state.Status == PipelineStatusManualReview {
		return IntakeRoleSupervisor
	}
	return IntakeRolePipelineRunner
}

func pipelinePersonaName(event PipelineEvent, state *PipelineState) string {
	switch pipelinePersonaRole(event, state) {
	case IntakeRoleReviewAgent:
		return "Review Cat"
	case IntakeRoleReleaseAgent:
		return "Release Cat"
	case IntakeRolePlatformAgent:
		return "Platform Cat"
	case IntakeRoleSupervisor:
		return "Supervisor Cat"
	default:
		return "Pipeline Cat"
	}
}

func completedForStage(stage string) string {
	switch strings.ToLower(stage) {
	case "plan":
		return "issue picked up"
	case "code":
		return "planning"
	case "review":
		return "implementation pass"
	case "fix":
		return "review feedback"
	case "pr":
		return "branch preparation"
	case "done":
		return "all pipeline stages"
	default:
		return "previous step"
	}
}

func nextForStage(stage string) string {
	switch strings.ToLower(stage) {
	case "plan":
		return "write the implementation plan"
	case "code":
		return "make the code changes"
	case "review":
		return "review the implementation"
	case "fix":
		return "apply requested fixes"
	case "pr":
		return "open or update the PR"
	case "done":
		return "release or close out"
	default:
		return "continue the next pipeline step"
	}
}

func userActionForStage(stage string, state *PipelineState) string {
	if state != nil {
		switch state.Status {
		case PipelineStatusPaused:
			return "resume when ready"
		case PipelineStatusManualReview:
			return "review the manual blocker"
		case PipelineStatusFailed:
			return "review the recovery note"
		}
	}
	switch strings.ToLower(stage) {
	case "review", "pr":
		return "review when requested"
	default:
		return "none right now"
	}
}

func reviewNext(state *PipelineState) string {
	if state != nil && state.Review != nil && !state.Review.AllMet {
		return "Pipeline Cat will run a fix pass"
	}
	return "checks and approval"
}

func reviewUserAction(state *PipelineState) string {
	if state != nil && state.Review != nil && !state.Review.AllMet {
		return "none right now"
	}
	return "approve or request changes when ready"
}
