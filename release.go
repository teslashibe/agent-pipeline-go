package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	ReleaseStageCandidate             = "release_candidate"
	ReleaseStageTagRelease            = "tag_release"
	ReleaseStageDeployPipelineStarted = "deploy_pipeline_started"
	ReleaseStageDeployVerified        = "deploy_verified"
	ReleaseStageDone                  = "done"

	ReleaseStatusPendingApproval = "pending_approval"
	ReleaseStatusRunning         = "running"
	ReleaseStatusCompleted       = "completed"
	ReleaseStatusFailed          = "failed"
	ReleaseStatusEscalated       = "escalated"
	ReleaseStatusRollback        = "rollback_required"
)

type ReleaseState struct {
	Workspace    string                 `json:"workspace,omitempty"`
	Repo         string                 `json:"repo,omitempty"`
	PRNumber     int                    `json:"pr_number,omitempty"`
	CommitSHA    string                 `json:"commit_sha,omitempty"`
	Stage        string                 `json:"stage,omitempty"`
	Status       string                 `json:"status,omitempty"`
	Policy       WorkspaceReleasePolicy `json:"policy,omitempty"`
	Approval     *ReleaseApprovalState  `json:"approval,omitempty"`
	Tag          string                 `json:"tag,omitempty"`
	LatestTag    string                 `json:"latest_tag,omitempty"`
	ReleaseNotes string                 `json:"release_notes,omitempty"`
	Deployment   *ReleaseDeployment     `json:"deployment,omitempty"`
	Rollback     *ReleaseRecovery       `json:"rollback,omitempty"`
	Escalation   *ReleaseRecovery       `json:"escalation,omitempty"`
	Error        string                 `json:"error,omitempty"`
	StartedAt    time.Time              `json:"started_at,omitempty"`
	UpdatedAt    time.Time              `json:"updated_at,omitempty"`
	CompletedAt  *time.Time             `json:"completed_at,omitempty"`
	AuditEvents  []ReleaseAuditEvent    `json:"audit_events,omitempty"`
}

type ReleaseApprovalState struct {
	Required  bool      `json:"required"`
	Status    string    `json:"status"`
	Actor     string    `json:"actor,omitempty"`
	Source    string    `json:"source,omitempty"`
	DecidedAt time.Time `json:"decided_at,omitempty"`
	Feedback  string    `json:"feedback,omitempty"`
}

type ReleaseDeployment struct {
	ID         string    `json:"id,omitempty"`
	Pipeline   string    `json:"pipeline,omitempty"`
	Status     string    `json:"status,omitempty"`
	StartedAt  time.Time `json:"started_at,omitempty"`
	VerifiedAt time.Time `json:"verified_at,omitempty"`
	Error      string    `json:"error,omitempty"`
}

type ReleaseRecovery struct {
	Status string    `json:"status,omitempty"`
	Actor  string    `json:"actor,omitempty"`
	Source string    `json:"source,omitempty"`
	Note   string    `json:"note,omitempty"`
	Time   time.Time `json:"time,omitempty"`
}

type ReleaseAuditEvent struct {
	ID             string         `json:"id"`
	Time           time.Time      `json:"time"`
	Source         string         `json:"source"`
	Action         string         `json:"action"`
	Actor          string         `json:"actor,omitempty"`
	Tag            string         `json:"tag,omitempty"`
	CommitSHA      string         `json:"commit_sha,omitempty"`
	Workspace      string         `json:"workspace,omitempty"`
	Repo           string         `json:"repo,omitempty"`
	DeploymentID   string         `json:"deployment_id,omitempty"`
	SlackTeam      string         `json:"slack_team,omitempty"`
	SlackChannel   string         `json:"slack_channel,omitempty"`
	SlackThreadTS  string         `json:"slack_thread_ts,omitempty"`
	ResultingState string         `json:"resulting_state,omitempty"`
	Stage          string         `json:"stage,omitempty"`
	Body           string         `json:"body,omitempty"`
	SlackThread    SlackThreadRef `json:"slack_thread,omitempty"`
}

type ReleaseStartInput struct {
	Workspace   Workspace
	Repo        string
	PRNumber    int
	CommitSHA   string
	SemverBump  string
	Actor       SlackActor
	Slack       SlackThreadRef
	Approved    bool
	ApprovalSrc string
	Now         time.Time
}

type ReleaseResult struct {
	State   *PipelineState `json:"state,omitempty"`
	Release *ReleaseState  `json:"release,omitempty"`
	Status  string         `json:"status"`
	Message string         `json:"message,omitempty"`
}

type ReleaseGitClient interface {
	LatestTag(ctx context.Context, repo string) (string, error)
	CreateTag(ctx context.Context, repo, tag, commitSHA, notes string) error
	PushTag(ctx context.Context, repo, tag string) error
}

type DeployTracker interface {
	StartDeployment(ctx context.Context, repo, tag, commitSHA, pipeline string) (*ReleaseDeployment, error)
	VerifyDeployment(ctx context.Context, deploymentID string) (*ReleaseDeployment, error)
}

type ReleaseService struct {
	Git    ReleaseGitClient
	Deploy DeployTracker
	Store  *DiskStore
	Now    func() time.Time
}

// SyntheticDeployTracker records the handoff shape expected by the release
// agent without requiring live k8s access.
type SyntheticDeployTracker struct {
	Now func() time.Time
}

func (s SyntheticDeployTracker) StartDeployment(_ context.Context, repo, tag, commitSHA, pipeline string) (*ReleaseDeployment, error) {
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	id := strings.ReplaceAll(repo, "/", "-") + "-" + strings.TrimPrefix(tag, "v")
	if strings.TrimSpace(commitSHA) != "" && len(commitSHA) >= 7 {
		id += "-" + commitSHA[:7]
	}
	return &ReleaseDeployment{ID: id, Pipeline: pipeline, Status: "started", StartedAt: now}, nil
}

func (s SyntheticDeployTracker) VerifyDeployment(_ context.Context, deploymentID string) (*ReleaseDeployment, error) {
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	return &ReleaseDeployment{ID: deploymentID, Status: "verified", VerifiedAt: now}, nil
}

func (s ReleaseService) Start(ctx context.Context, state *PipelineState, in ReleaseStartInput) (ReleaseResult, error) {
	if state == nil {
		return ReleaseResult{}, errors.New("release: pipeline state is required")
	}
	if s.Git == nil {
		return ReleaseResult{}, errors.New("release: git client is required")
	}
	if s.Deploy == nil {
		return ReleaseResult{}, errors.New("release: deploy tracker is required")
	}
	repo := strings.TrimSpace(firstNonEmptyIntake(in.Repo, state.Repo))
	if repo == "" {
		return ReleaseResult{}, errors.New("release: repo is required")
	}
	commitSHA := strings.TrimSpace(in.CommitSHA)
	if commitSHA == "" {
		return ReleaseResult{}, errors.New("release: commit SHA is required")
	}
	now := in.Now
	if now.IsZero() {
		now = s.now()
	}
	workspaceID := strings.TrimSpace(in.Workspace.ID)
	policy := in.Workspace.Release.EffectiveForRepo(repo)
	requiredApproval := policy.RequireApproval != nil && *policy.RequireApproval
	if !requiredApproval && policy.AutoRelease {
		in.Approved = true
		if in.ApprovalSrc == "" {
			in.ApprovalSrc = "policy"
		}
	}

	if state.Release == nil || state.Release.CommitSHA != commitSHA || state.Release.Repo != repo {
		state.Release = &ReleaseState{
			Workspace: workspaceID,
			Repo:      repo,
			PRNumber:  firstNonZero(in.PRNumber, state.PRNumber),
			CommitSHA: commitSHA,
			Stage:     ReleaseStageCandidate,
			Status:    ReleaseStatusRunning,
			Policy:    policy,
			StartedAt: now,
			UpdatedAt: now,
			Approval:  &ReleaseApprovalState{Required: requiredApproval, Status: PipelineApprovalPending},
		}
		state.Release.appendAudit("release_candidate", in.Actor.GitHubLogin, state.Slack, now, "release candidate created")
		recordPipelineEvent(state, PipelineEventReleaseCandidate, "release candidate created", now)
	}
	rel := state.Release
	rel.Policy = policy
	rel.Workspace = workspaceID
	rel.Repo = repo
	rel.CommitSHA = commitSHA
	rel.UpdatedAt = now
	if in.Slack.TeamID != "" || in.Slack.ChannelID != "" || in.Slack.ThreadTS != "" || in.Slack.ParentTS != "" {
		state.Slack = mergeSlackThread(state.Slack, in.Slack)
	}
	if in.Approved || rel.Approval != nil && rel.Approval.Status == PipelineApprovalApproved {
		rel.Approval = &ReleaseApprovalState{
			Required:  requiredApproval,
			Status:    PipelineApprovalApproved,
			Actor:     firstNonEmptyIntake(in.Actor.GitHubLogin, rel.ApprovalActor()),
			Source:    firstNonEmptyIntake(in.ApprovalSrc, "manual"),
			DecidedAt: now,
		}
		rel.appendAudit("release_approved", rel.Approval.Actor, state.Slack, now, rel.Approval.Source)
	}
	if requiredApproval && (rel.Approval == nil || rel.Approval.Status != PipelineApprovalApproved) {
		rel.Status = ReleaseStatusPendingApproval
		rel.Stage = ReleaseStageCandidate
		state.Status = PipelineStatusPaused
		state.Stage = ReleaseStageCandidate
		state.Error = "release approval is required before tag creation"
		rel.Error = state.Error
		rel.appendAudit("release_approval_required", in.Actor.GitHubLogin, state.Slack, now, state.Error)
		recordPipelineEvent(state, PipelineEventApprovalRequested, state.Error, now)
		s.persist(state)
		return ReleaseResult{State: state, Release: rel, Status: rel.Status, Message: state.Error}, nil
	}

	latest, err := s.Git.LatestTag(ctx, repo)
	if err != nil {
		return s.fail(state, "latest_tag", in.Actor.GitHubLogin, state.Slack, now, err)
	}
	rel.LatestTag = strings.TrimSpace(latest)
	tag, err := CalculateNextTag(policy, rel.LatestTag, firstNonEmptyIntake(in.SemverBump, policy.SemverBump))
	if err != nil {
		return s.fail(state, "calculate_version", in.Actor.GitHubLogin, state.Slack, now, err)
	}
	rel.Tag = tag
	rel.ReleaseNotes = buildReleaseNotes(rel)

	rel.Stage = ReleaseStageTagRelease
	rel.Status = ReleaseStatusRunning
	state.Status = PipelineStatusRunning
	state.Stage = ReleaseStageTagRelease
	state.Error = ""
	rel.appendAudit("tag_release_started", in.Actor.GitHubLogin, state.Slack, now, tag)
	if err := s.Git.CreateTag(ctx, repo, tag, commitSHA, rel.ReleaseNotes); err != nil {
		return s.fail(state, "create_tag", in.Actor.GitHubLogin, state.Slack, now, err)
	}
	if err := s.Git.PushTag(ctx, repo, tag); err != nil {
		return s.fail(state, "push_tag", in.Actor.GitHubLogin, state.Slack, now, err)
	}
	rel.appendAudit("tag_pushed", in.Actor.GitHubLogin, state.Slack, now, tag)
	recordPipelineEvent(state, PipelineEventReleaseTagged, tag, now)

	rel.Stage = ReleaseStageDeployPipelineStarted
	state.Stage = ReleaseStageDeployPipelineStarted
	deployment, err := s.Deploy.StartDeployment(ctx, repo, tag, commitSHA, policy.DeploymentPipeline)
	if err != nil {
		return s.fail(state, "deploy_start", in.Actor.GitHubLogin, state.Slack, now, err)
	}
	if deployment == nil {
		deployment = &ReleaseDeployment{}
	}
	if deployment.StartedAt.IsZero() {
		deployment.StartedAt = now
	}
	if deployment.Pipeline == "" {
		deployment.Pipeline = policy.DeploymentPipeline
	}
	rel.Deployment = deployment
	rel.appendAudit("deploy_pipeline_started", in.Actor.GitHubLogin, state.Slack, now, deployment.ID)
	recordPipelineEvent(state, PipelineEventDeployStarted, deployment.ID, now)

	verified, err := s.Deploy.VerifyDeployment(ctx, deployment.ID)
	if err != nil {
		return s.fail(state, "deploy_verify", in.Actor.GitHubLogin, state.Slack, now, err)
	}
	if verified != nil {
		rel.Deployment = verified
	}
	if rel.Deployment != nil && rel.Deployment.VerifiedAt.IsZero() {
		rel.Deployment.VerifiedAt = now
	}
	rel.Stage = ReleaseStageDeployVerified
	state.Stage = ReleaseStageDeployVerified
	rel.appendAudit("deploy_verified", in.Actor.GitHubLogin, state.Slack, now, rel.deploymentID())
	recordPipelineEvent(state, PipelineEventDeployVerified, rel.deploymentID(), now)

	rel.Stage = ReleaseStageDone
	rel.Status = ReleaseStatusCompleted
	state.Stage = ReleaseStageDone
	state.Status = PipelineStatusCompleted
	state.Error = ""
	done := now
	rel.CompletedAt = &done
	state.EndedAt = &done
	rel.appendAudit("release_done", in.Actor.GitHubLogin, state.Slack, now, tag)
	s.persist(state)
	return ReleaseResult{State: state, Release: rel, Status: rel.Status, Message: "release completed"}, nil
}

func (s ReleaseService) fail(state *PipelineState, action, actor string, slack SlackThreadRef, now time.Time, err error) (ReleaseResult, error) {
	rel := state.Release
	if rel == nil {
		rel = &ReleaseState{}
		state.Release = rel
	}
	rel.Status = ReleaseStatusFailed
	rel.Error = err.Error()
	rel.UpdatedAt = now
	state.Status = PipelineStatusFailed
	state.Error = err.Error()
	state.Stage = firstNonEmptyIntake(rel.Stage, state.Stage)
	rel.appendAudit(action+"_failed", actor, slack, now, err.Error())
	recordPipelineEvent(state, PipelineEventFailed, err.Error(), now)
	s.persist(state)
	return ReleaseResult{State: state, Release: rel, Status: rel.Status, Message: err.Error()}, nil
}

func (s ReleaseService) persist(state *PipelineState) {
	if s.Store != nil {
		_ = s.Store.WriteState(state, 0)
	}
}

func (s ReleaseService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func CalculateNextTag(policy WorkspaceReleasePolicy, latestTag, requestedBump string) (string, error) {
	policy = policy.EffectiveForRepo("")
	switch strings.TrimSpace(policy.TagStrategy) {
	case "", ReleaseTagStrategySemver:
		bump := strings.TrimSpace(firstNonEmptyIntake(requestedBump, policy.SemverBump, ReleaseSemverPatch))
		major, minor, patch, err := parseSemverTag(latestTag)
		if err != nil {
			return "", err
		}
		switch bump {
		case ReleaseSemverMajor:
			major++
			minor = 0
			patch = 0
		case ReleaseSemverMinor:
			minor++
			patch = 0
		case "", ReleaseSemverPatch:
			patch++
		default:
			return "", fmt.Errorf("release: unsupported semver bump %q", bump)
		}
		return fmt.Sprintf("v%d.%d.%d", major, minor, patch), nil
	case ReleaseTagStrategyStatic:
		if strings.TrimSpace(policy.StaticTag) == "" {
			return "", errors.New("release: static tag strategy requires static_tag")
		}
		return strings.TrimSpace(policy.StaticTag), nil
	default:
		return "", fmt.Errorf("release: unsupported tag strategy %q", policy.TagStrategy)
	}
}

func parseSemverTag(tag string) (int, int, int, error) {
	tag = strings.TrimSpace(strings.TrimPrefix(tag, "v"))
	if tag == "" {
		return 0, 0, 0, nil
	}
	parts := strings.Split(tag, ".")
	if len(parts) != 3 {
		return 0, 0, 0, fmt.Errorf("release: latest tag %q is not semver", tag)
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, 0, fmt.Errorf("release: latest tag %q is not semver", tag)
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, 0, fmt.Errorf("release: latest tag %q is not semver", tag)
	}
	patch, err := strconv.Atoi(parts[2])
	if err != nil {
		return 0, 0, 0, fmt.Errorf("release: latest tag %q is not semver", tag)
	}
	return major, minor, patch, nil
}

func buildReleaseNotes(rel *ReleaseState) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Release %s\n\n", rel.Tag)
	fmt.Fprintf(&b, "- Repo: %s\n", rel.Repo)
	fmt.Fprintf(&b, "- Commit: %s\n", rel.CommitSHA)
	if rel.PRNumber > 0 {
		fmt.Fprintf(&b, "- Pull request: #%d\n", rel.PRNumber)
	}
	return b.String()
}

func (r *ReleaseState) appendAudit(action, actor string, slack SlackThreadRef, now time.Time, body string) {
	if r == nil {
		return
	}
	r.AuditEvents = append(r.AuditEvents, ReleaseAuditEvent{
		ID:             fmt.Sprintf("release_audit_%d", len(r.AuditEvents)+1),
		Time:           now,
		Source:         "release_agent",
		Action:         action,
		Actor:          strings.TrimSpace(actor),
		Tag:            r.Tag,
		CommitSHA:      r.CommitSHA,
		Workspace:      r.Workspace,
		Repo:           r.Repo,
		DeploymentID:   r.deploymentID(),
		SlackTeam:      slack.TeamID,
		SlackChannel:   slack.ChannelID,
		SlackThreadTS:  firstNonEmptyIntake(slack.ThreadTS, slack.ParentTS),
		ResultingState: r.Status,
		Stage:          r.Stage,
		Body:           strings.TrimSpace(body),
		SlackThread:    slack,
	})
}

func (r *ReleaseState) deploymentID() string {
	if r == nil || r.Deployment == nil {
		return ""
	}
	return r.Deployment.ID
}

func (r *ReleaseState) ApprovalActor() string {
	if r == nil || r.Approval == nil {
		return ""
	}
	return r.Approval.Actor
}

func mergeSlackThread(a, b SlackThreadRef) SlackThreadRef {
	if b.TeamID != "" {
		a.TeamID = b.TeamID
	}
	if b.ChannelID != "" {
		a.ChannelID = b.ChannelID
	}
	if b.ChannelName != "" {
		a.ChannelName = b.ChannelName
	}
	if b.ParentTS != "" {
		a.ParentTS = b.ParentTS
	}
	if b.ThreadTS != "" {
		a.ThreadTS = b.ThreadTS
	}
	if b.Permalink != "" {
		a.Permalink = b.Permalink
	}
	if b.LastActionID != "" {
		a.LastActionID = b.LastActionID
	}
	return a
}

func firstNonZero(values ...int) int {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}
