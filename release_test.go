package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestReleaseServiceSuccessfulTagDeployHandoff(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	state := releasePipelineState()
	state.Slack = SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"}
	git := &fakeReleaseGit{latestTag: "v1.2.3"}
	deploy := &fakeDeployTracker{deployment: &ReleaseDeployment{ID: "deploy-42", Status: "started"}}
	result, err := (ReleaseService{Git: git, Deploy: deploy, Store: store, Now: func() time.Time { return now }}).Start(context.Background(), state, ReleaseStartInput{
		Workspace: releaseWorkspace(false, false),
		Repo:      state.Repo,
		PRNumber:  state.PRNumber,
		CommitSHA: "abc123",
		Actor:     SlackActor{GitHubLogin: "maintainer"},
		Now:       now,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if result.Status != ReleaseStatusCompleted || state.Status != PipelineStatusCompleted || state.Stage != ReleaseStageDone {
		t.Fatalf("result/status = %#v state=%#v", result, state)
	}
	if state.Release.Tag != "v1.2.4" || state.Release.Deployment.ID != "deploy-42" || !strings.Contains(state.Release.ReleaseNotes, "abc123") {
		t.Fatalf("release = %#v", state.Release)
	}
	if len(git.created) != 1 || len(git.pushed) != 1 || git.pushed[0] != "v1.2.4" {
		t.Fatalf("git created=%#v pushed=%#v", git.created, git.pushed)
	}
	if len(state.Release.AuditEvents) < 6 {
		t.Fatalf("audit events = %#v", state.Release.AuditEvents)
	}
	last := state.Release.AuditEvents[len(state.Release.AuditEvents)-1]
	if last.Actor != "maintainer" || last.Tag != "v1.2.4" || last.CommitSHA != "abc123" || last.Workspace != "verum" || last.Repo != state.Repo || last.DeploymentID != "deploy-42" || last.SlackThreadTS == "" {
		t.Fatalf("last audit = %#v", last)
	}
	got, ok := store.ReadState(state.ID)
	if !ok || got.Release == nil || got.Release.Tag != "v1.2.4" {
		t.Fatalf("persisted = %#v ok=%v", got, ok)
	}
}

func TestReleaseServiceBlockedApproval(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := releasePipelineState()
	git := &fakeReleaseGit{latestTag: "v1.2.3"}
	result, err := (ReleaseService{Git: git, Deploy: &fakeDeployTracker{}, Now: func() time.Time { return now }}).Start(context.Background(), state, ReleaseStartInput{
		Workspace: releaseWorkspace(false, true),
		Repo:      state.Repo,
		CommitSHA: "abc123",
		Actor:     SlackActor{GitHubLogin: "maintainer"},
		Now:       now,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if result.Status != ReleaseStatusPendingApproval || state.Status != PipelineStatusPaused || state.Stage != ReleaseStageCandidate {
		t.Fatalf("state = %#v result=%#v", state, result)
	}
	if len(git.created) != 0 || len(git.pushed) != 0 {
		t.Fatalf("tag side effects happened before approval: created=%#v pushed=%#v", git.created, git.pushed)
	}
	if state.Release.Approval == nil || !state.Release.Approval.Required || state.Release.Approval.Status != PipelineApprovalPending {
		t.Fatalf("approval = %#v", state.Release.Approval)
	}
}

func TestReleaseServiceFailedTagPush(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := releasePipelineState()
	git := &fakeReleaseGit{latestTag: "v1.2.3", pushErr: errors.New("push rejected")}
	result, err := (ReleaseService{Git: git, Deploy: &fakeDeployTracker{}, Now: func() time.Time { return now }}).Start(context.Background(), state, ReleaseStartInput{
		Workspace: releaseWorkspace(false, false),
		Repo:      state.Repo,
		CommitSHA: "abc123",
		Actor:     SlackActor{GitHubLogin: "maintainer"},
		Now:       now,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if result.Status != ReleaseStatusFailed || state.Status != PipelineStatusFailed || !strings.Contains(state.Release.Error, "push rejected") {
		t.Fatalf("state = %#v result=%#v", state.Release, result)
	}
	if len(git.created) != 1 || len(git.pushed) != 0 {
		t.Fatalf("git created=%#v pushed=%#v", git.created, git.pushed)
	}
}

func TestReleaseServiceFailedDeploy(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := releasePipelineState()
	deploy := &fakeDeployTracker{startErr: errors.New("k8s handoff failed")}
	result, err := (ReleaseService{Git: &fakeReleaseGit{latestTag: "v1.2.3"}, Deploy: deploy, Now: func() time.Time { return now }}).Start(context.Background(), state, ReleaseStartInput{
		Workspace: releaseWorkspace(false, false),
		Repo:      state.Repo,
		CommitSHA: "abc123",
		Actor:     SlackActor{GitHubLogin: "maintainer"},
		Now:       now,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if result.Status != ReleaseStatusFailed || state.Status != PipelineStatusFailed || !strings.Contains(state.Release.Error, "k8s handoff failed") {
		t.Fatalf("state = %#v result=%#v", state.Release, result)
	}
}

func TestReleaseRollbackEscalationCommands(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := releasePipelineState()
	state.Release = &ReleaseState{
		Workspace:  "verum",
		Repo:       state.Repo,
		CommitSHA:  "abc123",
		Tag:        "v1.2.4",
		Stage:      ReleaseStageDeployPipelineStarted,
		Status:     ReleaseStatusFailed,
		Deployment: &ReleaseDeployment{ID: "deploy-42"},
	}
	result, err := HandlePipelineCommand(state, PipelineCommandInput{
		ActionID: "act_rollback",
		Command:  PipelineCommandRollbackRelease,
		Actor:    SlackActor{SlackUserID: "U123", GitHubLogin: "maintainer", Roles: []string{IntakeRoleMaintainer}},
		Body:     "roll back staging",
		Now:      now,
		Slack:    SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"},
	})
	if err != nil {
		t.Fatalf("rollback command: %v", err)
	}
	if result.Command != PipelineCommandRollbackRelease || state.Release.Status != ReleaseStatusRollback || state.Release.Rollback == nil {
		t.Fatalf("rollback state = result %#v release %#v", result, state.Release)
	}
	if len(state.Release.AuditEvents) != 1 || state.Release.AuditEvents[0].DeploymentID != "deploy-42" {
		t.Fatalf("rollback audit = %#v", state.Release.AuditEvents)
	}

	state.Status = PipelineStatusFailed
	result, err = HandlePipelineCommand(state, PipelineCommandInput{
		ActionID: "act_escalate",
		Command:  PipelineCommandEscalateRelease,
		Actor:    SlackActor{SlackUserID: "U123", GitHubLogin: "maintainer", Roles: []string{IntakeRoleMaintainer}},
		Body:     "page release owner",
		Now:      now.Add(time.Minute),
		Slack:    SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"},
	})
	if err != nil {
		t.Fatalf("escalate command: %v", err)
	}
	if result.Command != PipelineCommandEscalateRelease || state.Release.Status != ReleaseStatusEscalated || state.Release.Escalation == nil {
		t.Fatalf("escalation state = result %#v release %#v", result, state.Release)
	}
	if len(state.Release.AuditEvents) != 2 || state.Release.AuditEvents[1].Action != "release_escalated" {
		t.Fatalf("release audit = %#v", state.Release.AuditEvents)
	}
}

func releasePipelineState() *PipelineState {
	return &PipelineState{
		ID:        "agent-release-28",
		Repo:      "teslashibe/agent-pipeline-go",
		Issue:     28,
		Status:    PipelineStatusCompleted,
		Stage:     "done",
		PRNumber:  12,
		PRURL:     "https://github.com/teslashibe/agent-pipeline-go/pull/12",
		StartedAt: time.Date(2026, 6, 22, 11, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 6, 22, 11, 30, 0, 0, time.UTC),
	}
}

func releaseWorkspace(autoRelease, requireApproval bool) Workspace {
	return Workspace{
		ID: "verum",
		Release: WorkspaceReleasePolicy{
			AutoRelease:        autoRelease,
			RequireApproval:    &requireApproval,
			TagStrategy:        ReleaseTagStrategySemver,
			SemverBump:         ReleaseSemverPatch,
			DeploymentPipeline: "k8s",
		},
	}
}

type fakeReleaseGit struct {
	latestTag string
	latestErr error
	createErr error
	pushErr   error
	created   []string
	pushed    []string
}

func (f *fakeReleaseGit) LatestTag(context.Context, string) (string, error) {
	return f.latestTag, f.latestErr
}

func (f *fakeReleaseGit) CreateTag(_ context.Context, _ string, tag, _ string, _ string) error {
	if f.createErr != nil {
		return f.createErr
	}
	f.created = append(f.created, tag)
	return nil
}

func (f *fakeReleaseGit) PushTag(_ context.Context, _ string, tag string) error {
	if f.pushErr != nil {
		return f.pushErr
	}
	f.pushed = append(f.pushed, tag)
	return nil
}

type fakeDeployTracker struct {
	deployment *ReleaseDeployment
	startErr   error
	verifyErr  error
}

func (f *fakeDeployTracker) StartDeployment(context.Context, string, string, string, string) (*ReleaseDeployment, error) {
	if f.startErr != nil {
		return nil, f.startErr
	}
	if f.deployment != nil {
		return f.deployment, nil
	}
	return &ReleaseDeployment{ID: "deploy-1", Status: "started"}, nil
}

func (f *fakeDeployTracker) VerifyDeployment(context.Context, string) (*ReleaseDeployment, error) {
	if f.verifyErr != nil {
		return nil, f.verifyErr
	}
	if f.deployment != nil {
		out := *f.deployment
		out.Status = "verified"
		return &out, nil
	}
	return &ReleaseDeployment{ID: "deploy-1", Status: "verified"}, nil
}
