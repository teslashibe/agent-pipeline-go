package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// harnessPipelineStore is the read surface of the core pipeline store used by
// waitHarnessPipeline, letting the harness avoid naming the unexported core type.
type harnessPipelineStore interface {
	Get(id string) (*PipelineState, bool)
	Done(id string) (<-chan struct{}, bool)
}

func TestSlackToDoneHarnessSingleRepoVerumFlow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 22, 14, 0, 0, 0, time.UTC)
	repoDir := newHarnessGitRepo(t)
	pipelineDisk := NewDiskStoreAt(t.TempDir())
	if err := pipelineDisk.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	ghCLI := newHarnessGHCLI()
	provider := &harnessProvider{push: true, gh: ghCLI}
	restoreProvider := stubHarnessProvider(t, provider)
	defer restoreProvider()
	restoreGH := stubHarnessGHCLI(t, ghCLI)
	defer restoreGH()

	intakeStore := NewIntakeDiskStoreAt(t.TempDir())
	slack := &harnessSlack{thread: SlackThreadRef{
		TeamID:    "T123",
		ChannelID: "C-verum",
		ParentTS:  "1710000000.000100",
		ThreadTS:  "1710000000.000100",
		Permalink: "https://example.slack.com/archives/C-verum/p1710000000000100",
	}}
	workspace := harnessWorkspace("verum", "teslashibe/verum", nil)
	intake := IntakeService{
		Store:      intakeStore,
		Workspaces: &WorkspaceRegistry{Workspaces: []Workspace{workspace}},
		Slack:      slack,
		Now:        func() time.Time { return now },
	}
	req := harnessIntakeRequest("verum", "teslashibe/verum", 123)
	state, resumed, err := intake.OpenOrResumeSlackThread(req)
	if err != nil {
		t.Fatalf("OpenOrResumeSlackThread: %v", err)
	}
	if resumed || slack.posts != 1 || state.Status != IntakeStatusScoping {
		t.Fatalf("initial intake resumed=%v posts=%d state=%#v", resumed, slack.posts, state)
	}
	again, resumed, err := intake.OpenOrResumeSlackThread(req)
	if err != nil {
		t.Fatalf("duplicate OpenOrResumeSlackThread: %v", err)
	}
	if !resumed || again.ID != state.ID || slack.posts != 1 {
		t.Fatalf("duplicate intake created work: resumed=%v state=%#v posts=%d", resumed, again, slack.posts)
	}

	github := newHarnessGitHub()
	github.putIssue("teslashibe/verum", 123, []string{ScopedTicketLabel, ReadyForDevLabel})
	scoped := ScopedTicketService{GitHub: github, Store: intakeStore, Now: func() time.Time { return now }}
	draft := harnessDraft("verum", "teslashibe/verum", nil)
	finalized, err := scoped.FinalizeTicket(ctx, state, workspace, draft, harnessMaintainer(), "act_finalize")
	if err != nil {
		t.Fatalf("FinalizeTicket: %v", err)
	}
	if finalized.Ticket.Repo != "teslashibe/verum" || state.Status != IntakeStatusScopedTicket || len(state.ScopePackets) != 1 {
		t.Fatalf("finalized=%#v state=%#v", finalized, state)
	}
	approved, err := scoped.ApproveTicket(ctx, state, harnessMaintainer(), "act_scope_approve", "ready for dev")
	if err != nil {
		t.Fatalf("ApproveTicket: %v", err)
	}
	if approved.State != IntakeStatusApprovedForDev || !github.hasLabel("teslashibe/verum", 123, ReadyForDevLabel) {
		t.Fatalf("approved=%#v labels=%#v", approved, github.labels)
	}

	starter := PipelineStarterFunc(func(ctx context.Context, cfg PipelineConfig) (string, error) {
		cfg.RepoDir = repoDir
		cfg.WorktreeParent = harnessWorktreeParent(t)
		cfg.RemoveWorktree = true
		store := NewPipelineStore()
		started, err := RunPipeline(ctx, NewGH("fake-gh"), cfg, store)
		if err != nil {
			return "", err
		}
		final := waitHarnessPipeline(t, store, started.ID)
		if err := pipelineDisk.WriteState(final, 0); err != nil {
			return "", err
		}
		return final.ID, nil
	})
	handoff := HandoffService{
		GitHub:  github,
		Slack:   slack,
		Store:   intakeStore,
		Starter: starter,
		Now:     func() time.Time { return now },
	}
	result, err := handoff.Start(ctx, state, HandoffInput{
		ActionID:       "act_run",
		Actor:          harnessRunner(),
		Workspace:      &workspace,
		RepoDir:        repoDir,
		WorktreeParent: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("handoff Start: %v", err)
	}
	if result.Command.State != IntakeStatusHandedOff || len(result.PipelineIDs) != 1 {
		t.Fatalf("handoff result = %#v", result)
	}
	pipelineID := result.PipelineIDs[0]
	final, ok := pipelineDisk.ReadState(pipelineID)
	if !ok {
		t.Fatalf("pipeline %s not persisted", pipelineID)
	}
	if final.Status != PipelineStatusCompleted || final.Stage != "done" || final.PRNumber == 0 || final.Review == nil || !final.Review.AllMet {
		t.Fatalf("final pipeline = %#v", final)
	}
	if len(ghCLI.openedPRs) != 1 || !ghCLI.readyPRs[1] {
		t.Fatalf("prs=%#v ready=%#v", ghCLI.openedPRs, ghCLI.readyPRs)
	}

	adapter := SlackPipelineAdapter{
		Store: pipelineDisk,
		Identity: NewSlackIdentityMapper([]SlackUserMapping{{
			SlackUserID: "U123",
			GitHubLogin: "maintainer-login",
			Roles:       []string{IntakeRoleMaintainer},
		}}),
		Now: func() time.Time { return now },
	}
	approval, err := adapter.HandleInteraction(harnessPipelinePayload(t, pipelineID, PipelineCommandApprove, "pipe_act_approve", "ship it"))
	if err != nil {
		t.Fatalf("pipeline approve: %v", err)
	}
	if approval.Command != PipelineCommandApprove || !approval.Reevaluate {
		t.Fatalf("approval result = %#v", approval)
	}
	afterApproval, _ := pipelineDisk.ReadState(pipelineID)
	if afterApproval.Approval == nil || afterApproval.Approval.Status != PipelineApprovalApproved || afterApproval.MergeEligibility == nil || !afterApproval.MergeEligibility.Eligible {
		t.Fatalf("approved state = %#v", afterApproval)
	}

	changeState := *final
	changeState.ID = pipelineID + "-changes"
	changeState.ProcessedActions = nil
	changeState.AuditEvents = nil
	if err := pipelineDisk.WriteState(&changeState, 0); err != nil {
		t.Fatal(err)
	}
	changes, err := adapter.HandleInteraction(harnessPipelinePayload(t, changeState.ID, PipelineCommandRequestChanges, "pipe_act_changes", "tighten tests"))
	if err != nil {
		t.Fatalf("pipeline request changes: %v", err)
	}
	afterChanges, _ := pipelineDisk.ReadState(changeState.ID)
	if changes.Command != PipelineCommandRequestChanges || afterChanges.Status != PipelineStatusPaused || afterChanges.Stage != "fix" {
		t.Fatalf("request changes result=%#v state=%#v", changes, afterChanges)
	}
}

func TestSlackToDoneHarnessSmoreDependencyFlow(t *testing.T) {
	ctx := context.Background()
	store := NewIntakeDiskStoreAt(t.TempDir())
	state := harnessApprovedState(t, "smore", "teslashibe/smore", 77, []RepoImpact{
		{Repo: "teslashibe/shared-packages", Role: "dependency", ChangeType: "shared_package", OwnerRole: IntakeRoleMaintainer},
		{Repo: "teslashibe/smore", Role: "primary", ChangeType: "app", OwnerRole: IntakeRoleMaintainer, DependsOn: "teslashibe/shared-packages"},
	}, []GraphEdge{{From: "teslashibe/shared-packages", To: "teslashibe/smore"}})
	workspace := harnessWorkspace("smore", "teslashibe/smore", []string{"teslashibe/shared-packages"})
	github := newHarnessGitHub()
	github.putIssue("teslashibe/smore", 77, []string{ReadyForDevLabel})
	starter := &fakePipelineStarter{ids: []string{"pipe-shared"}}

	result, err := (HandoffService{
		GitHub:  github,
		Slack:   &harnessSlack{},
		Store:   store,
		Starter: starter,
		Now:     func() time.Time { return time.Date(2026, 6, 22, 15, 0, 0, 0, time.UTC) },
	}).Start(ctx, state, HandoffInput{
		ActionID:       "act_run_smore",
		Actor:          harnessRunner(),
		Workspace:      &workspace,
		RepoDir:        "/tmp/smore",
		WorktreeParent: "/tmp/worktrees",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(result.PipelineIDs) != 1 || result.PipelineIDs[0] != "pipe-shared" {
		t.Fatalf("pipeline IDs = %#v", result.PipelineIDs)
	}
	if len(github.created) != 1 || github.created[0].repo != "teslashibe/shared-packages" {
		t.Fatalf("created child issues = %#v", github.created)
	}
	if len(starter.configs) != 1 || starter.configs[0].Repo != "teslashibe/shared-packages" {
		t.Fatalf("started configs = %#v", starter.configs)
	}
	if state.Orchestration == nil || len(state.Orchestration.Nodes) != 3 {
		t.Fatalf("orchestration = %#v", state.Orchestration)
	}
	if state.Orchestration.Nodes[0].Status != OrchestrationNodeRunning || state.Orchestration.Nodes[1].Status != OrchestrationNodePending {
		t.Fatalf("node order/status = %#v", state.Orchestration.Nodes)
	}
}

func TestSlackToDoneHarnessSharedDependencyOrdersVerumAndSmore(t *testing.T) {
	ctx := context.Background()
	store := NewIntakeDiskStoreAt(t.TempDir())
	impacts := []RepoImpact{
		{Repo: "teslashibe/shared-packages", Role: "dependency", ChangeType: "shared_package", OwnerRole: IntakeRoleMaintainer},
		{Repo: "teslashibe/verum", Role: "primary", ChangeType: "app", OwnerRole: IntakeRoleMaintainer, DependsOn: "teslashibe/shared-packages"},
		{Repo: "teslashibe/smore", Role: "primary", ChangeType: "app", OwnerRole: IntakeRoleMaintainer, DependsOn: "teslashibe/shared-packages"},
	}
	state := harnessApprovedState(t, "platform", "teslashibe/shared-packages", 900, impacts, []GraphEdge{
		{From: "teslashibe/shared-packages", To: "teslashibe/verum"},
		{From: "teslashibe/shared-packages", To: "teslashibe/smore"},
	})
	workspace := harnessWorkspace("platform", "teslashibe/shared-packages", []string{"teslashibe/verum", "teslashibe/smore"})
	github := newHarnessGitHub()
	github.putIssue("teslashibe/shared-packages", 900, []string{ReadyForDevLabel})
	starter := &fakePipelineStarter{ids: []string{"pipe-shared"}}

	_, err := (HandoffService{
		GitHub:  github,
		Store:   store,
		Starter: starter,
		Now:     func() time.Time { return time.Date(2026, 6, 22, 15, 30, 0, 0, time.UTC) },
	}).Start(ctx, state, HandoffInput{
		ActionID:       "act_run_platform",
		Actor:          harnessRunner(),
		Workspace:      &workspace,
		RepoDir:        "/tmp/platform",
		WorktreeParent: "/tmp/worktrees",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if state.Orchestration == nil {
		t.Fatal("missing orchestration")
	}
	order := strings.Join(state.Orchestration.MergeOrder, ",")
	if !strings.HasPrefix(order, "teslashibe-shared-packages") {
		t.Fatalf("merge order = %q", order)
	}
	for _, node := range state.Orchestration.Nodes {
		if node.Repo == "teslashibe/verum" || node.Repo == "teslashibe/smore" {
			if !stringInSlice(node.Dependencies, "teslashibe-shared-packages") {
				t.Fatalf("app node missing shared dependency: %#v", node)
			}
			if node.Status != OrchestrationNodePending {
				t.Fatalf("dependent app started too early: %#v", node)
			}
		}
	}
	if len(starter.configs) != 1 || starter.configs[0].Repo != "teslashibe/shared-packages" {
		t.Fatalf("started configs = %#v", starter.configs)
	}
}

func TestSlackToDoneHarnessFailureAndRetryPaths(t *testing.T) {
	now := time.Date(2026, 6, 22, 16, 0, 0, 0, time.UTC)
	t.Run("slack replay rejected", func(t *testing.T) {
		server := &SlackHTTPServer{SigningSecret: "secret", Now: func() time.Time { return now }}
		body := []byte(`{"type":"block_actions"}`)
		req := httptestRequest(t, http.MethodPost, "/slack/interactivity", body)
		req.Header.Set("X-Slack-Request-Timestamp", fmt.Sprint(now.Add(-10*time.Minute).Unix()))
		req.Header.Set("X-Slack-Signature", signSlackBody("secret", req.Header.Get("X-Slack-Request-Timestamp"), body))
		rec := &harnessResponseWriter{header: http.Header{}}
		server.Handler().ServeHTTP(rec, req)
		if rec.status != http.StatusUnauthorized || !strings.Contains(rec.body.String(), "replay window") {
			t.Fatalf("status=%d body=%q", rec.status, rec.body.String())
		}
	})

	t.Run("duplicate Slack action is idempotent", func(t *testing.T) {
		store := NewDiskStoreAt(t.TempDir())
		if err := store.EnsureDir(); err != nil {
			t.Fatal(err)
		}
		state := pipelineCommandTestState(PipelineStatusCompleted, "done")
		state.Version = 0
		if err := store.WriteState(state, 0); err != nil {
			t.Fatal(err)
		}
		adapter := SlackPipelineAdapter{
			Store: store,
			Identity: NewSlackIdentityMapper([]SlackUserMapping{{
				SlackUserID: "U123",
				GitHubLogin: "maintainer",
				Roles:       []string{IntakeRoleMaintainer},
			}}),
			Now: func() time.Time { return now },
		}
		payload := harnessPipelinePayload(t, state.ID, PipelineCommandApprove, "pipe_duplicate", "ship")
		if _, err := adapter.HandleInteraction(payload); err != nil {
			t.Fatalf("first action: %v", err)
		}
		duplicate, err := adapter.HandleInteraction(payload)
		if err != nil {
			t.Fatalf("duplicate action: %v", err)
		}
		got, _ := store.ReadState(state.ID)
		if duplicate.Status != "duplicate" || len(got.AuditEvents) != 1 {
			t.Fatalf("duplicate=%#v audits=%#v", duplicate, got.AuditEvents)
		}
	})

	t.Run("provider no-push fails before PR", func(t *testing.T) {
		repoDir := newHarnessGitRepo(t)
		provider := &harnessProvider{push: false}
		restoreProvider := stubHarnessProvider(t, provider)
		defer restoreProvider()
		ghCLI := newHarnessGHCLI()
		restoreGH := stubHarnessGHCLI(t, ghCLI)
		defer restoreGH()
		store := NewPipelineStore()
		cfg := PipelineConfig{
			Provider:       ProviderCodex,
			Repo:           "teslashibe/verum",
			IssueNumber:    123,
			RepoDir:        repoDir,
			WorktreeParent: harnessWorktreeParent(t),
			StageTimeout:   time.Minute,
			Timeout:        time.Minute,
			RemoveWorktree: true,
		}
		started, err := RunPipeline(context.Background(), NewGH("fake-gh"), cfg, store)
		if err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		final := waitHarnessPipeline(t, store, started.ID)
		if final.Status != PipelineStatusFailed || final.Stage != "code" || final.Handoff == nil || !strings.Contains(final.Error, "no commits ahead") {
			t.Fatalf("final = %#v", final)
		}
		if len(ghCLI.openedPRs) != 0 {
			t.Fatalf("PR opened despite no push: %#v", ghCLI.openedPRs)
		}
	})

	t.Run("oversized PR body is bounded with overflow comment", func(t *testing.T) {
		repoDir := newHarnessGitRepo(t)
		ghCLI := newHarnessGHCLI()
		provider := &harnessProvider{push: true, oversizedPlan: true, gh: ghCLI}
		restoreProvider := stubHarnessProvider(t, provider)
		defer restoreProvider()
		restoreGH := stubHarnessGHCLI(t, ghCLI)
		defer restoreGH()
		store := NewPipelineStore()
		started, err := RunPipeline(context.Background(), NewGH("fake-gh"), PipelineConfig{
			Provider:       ProviderCodex,
			Repo:           "teslashibe/verum",
			IssueNumber:    123,
			RepoDir:        repoDir,
			WorktreeParent: harnessWorktreeParent(t),
			StageTimeout:   time.Minute,
			Timeout:        time.Minute,
			RemoveWorktree: true,
		}, store)
		if err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		final := waitHarnessPipeline(t, store, started.ID)
		if final.Status != PipelineStatusCompleted {
			t.Fatalf("final = %#v", final)
		}
		if len(ghCLI.openedPRs) != 1 || len(ghCLI.openedPRs[0].body) > githubMarkdownBodyCap {
			t.Fatalf("opened PRs = %#v", ghCLI.openedPRs)
		}
		if !fakeCommentsContain(ghCLI.prComments, "Generated Implementation Plan Details") {
			t.Fatalf("PR comments = %#v", ghCLI.prComments)
		}
	})

	t.Run("failed checks still block after approval", func(t *testing.T) {
		store := NewDiskStoreAt(t.TempDir())
		if err := store.EnsureDir(); err != nil {
			t.Fatal(err)
		}
		state := pipelineCommandTestState(PipelineStatusCompleted, "done")
		state.Version = 0
		state.Checks = &PipelineCheckSummary{Status: "failed", Failed: true, BlockingReason: "go test failed"}
		if err := store.WriteState(state, 0); err != nil {
			t.Fatal(err)
		}
		adapter := SlackPipelineAdapter{
			Store: store,
			Identity: NewSlackIdentityMapper([]SlackUserMapping{{
				SlackUserID: "U123",
				GitHubLogin: "maintainer",
				Roles:       []string{IntakeRoleMaintainer},
			}}),
			Now: func() time.Time { return now },
		}
		if _, err := adapter.HandleInteraction(harnessPipelinePayload(t, state.ID, PipelineCommandApprove, "pipe_failed_checks", "ship")); err != nil {
			t.Fatalf("approve failed checks: %v", err)
		}
		got, _ := store.ReadState(state.ID)
		if got.Approval == nil || got.Approval.Status != PipelineApprovalApproved || got.MergeEligibility == nil || got.MergeEligibility.Eligible || !strings.Contains(got.MergeEligibility.Reason, "go test failed") {
			t.Fatalf("state = %#v", got)
		}
	})
}

func harnessApprovedState(t *testing.T, app, repo string, issue int, impacts []RepoImpact, edges []GraphEdge) *IntakeState {
	t.Helper()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := &IntakeState{
		ID:             intakeStateID(repo, issue),
		SourceRepo:     repo,
		SourceIssue:    issue,
		SourceIssueURL: fmt.Sprintf("https://github.com/%s/issues/%d", repo, issue),
		SourceTitle:    "Scoped implementation",
		AppKey:         app,
		Status:         IntakeStatusApprovedForDev,
		Version:        3,
		Slack:          SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"},
		ScopedTicket:   &TicketRef{Repo: repo, IssueNumber: issue, URL: fmt.Sprintf("https://github.com/%s/issues/%d", repo, issue)},
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	workspace := harnessWorkspace(app, repo, repoListWithout(impacts, repo))
	draft := harnessDraft(app, repo, impacts)
	draft.ExecutionGraph = edges
	if err := populateScopedTicketGraph(state, workspace, draft, *state.ScopedTicket); err != nil {
		t.Fatalf("populateScopedTicketGraph: %v", err)
	}
	return state
}

func harnessWorkspace(app, primary string, deps []string) Workspace {
	return Workspace{
		ID:               app,
		DisplayName:      strings.Title(app),
		SlackChannel:     "#" + app + "-intake",
		PrimaryRepo:      primary,
		DependencyRepos:  deps,
		DefaultAgentRole: IntakeRoleScopingAgent,
		Roles: map[string][]string{
			IntakeRoleScopingAgent:   {"codex"},
			"approver":               {"maintainer"},
			IntakeRolePipelineRunner: {"maintainer"},
		},
		Ticket:   WorkspaceTicketRouting{Mode: WorkspaceTicketModeUpdateSource},
		Pipeline: WorkspacePipelineDefaults{Provider: ProviderCodex, BaseBranch: "main", MaxReviewIterations: 3},
	}
}

func harnessDraft(app, primary string, impacts []RepoImpact) ScopedTicketDraft {
	if len(impacts) == 0 {
		impacts = []RepoImpact{{Repo: primary, Role: "primary", ChangeType: "app", OwnerRole: IntakeRoleMaintainer}}
	}
	return ScopedTicketDraft{
		Title:          "Harness scoped implementation",
		SourceIssue:    TicketRef{Repo: primary, IssueNumber: 123, URL: fmt.Sprintf("https://github.com/%s/issues/123", primary)},
		SourceIssueURL: fmt.Sprintf("https://github.com/%s/issues/123", primary),
		SlackThreadURL: "https://example.slack.com/archives/C123/p1710000000000100",
		App:            app,
		IntakeStateID:  intakeStateID(primary, 123),
		Summary:        "Harness scope for Slack-to-done validation.",
		BeforeAfter: []BeforeAfterRow{{
			Area:   "Workflow",
			Before: "Manual handoff",
			After:  "Slack-scoped pipeline handoff",
		}},
		UserStories:      []string{"As a maintainer, I want the harness to validate the Slack-to-done flow, so that CI catches integration regressions."},
		Acceptance:       []string{"The scoped flow opens a PR and records Slack approval."},
		TechnicalScope:   []string{"Exercise intake, scoped ticket, handoff, pipeline, and Slack command adapters."},
		RepoImpacts:      impacts,
		OutOfScope:       []string{"Live Slack or GitHub API calls."},
		VerificationPlan: []string{"go test ./..."},
		Risks: []ScopedTicketRisk{{
			Risk:       "Harness misses cross-component state",
			Impact:     "Production regression escapes",
			Mitigation: "Assert persisted state, audit, labels, and PR handoff.",
		}},
		OriginalReport: "Original app report.",
	}
}

func harnessIntakeRequest(app, repo string, issue int) IntakeRequest {
	return IntakeRequest{
		Event:          IntakeRequestEvent,
		SchemaVersion:  IntakeSchemaVersion,
		IdempotencyKey: fmt.Sprintf("github:%s:issues/%d:intake-ready:v1", repo, issue),
		Source: IntakeSource{
			Repo:        repo,
			IssueNumber: issue,
			IssueURL:    fmt.Sprintf("https://github.com/%s/issues/%d", repo, issue),
			Title:       "Harness issue",
			Author:      "octo",
			Labels:      []string{DefaultIntakeReadyLabel},
		},
		WorkspaceHint: app,
		RoutingHints:  IntakeRoutingHints{AppKey: app, PrimaryRepo: repo, CandidateRepos: []string{repo}},
		Enrichment:    IntakeEnrichment{Status: "complete", Summary: "enriched report"},
	}
}

func harnessMaintainer() SlackActor {
	return SlackActor{SlackUserID: "U123", GitHubLogin: "octo", Roles: []string{IntakeRoleMaintainer}}
}

func harnessRunner() SlackActor {
	return SlackActor{SlackUserID: "U123", GitHubLogin: "octo", Roles: []string{IntakeRolePipelineRunner}}
}

type harnessProvider struct {
	push          bool
	oversizedPlan bool
	gh            *harnessGHCLI
}

func (p *harnessProvider) run(ctx context.Context, _ PipelineConfig, stage, workDir, _ string) (*StageResult, error) {
	switch stage {
	case "plan":
		plan := `## User Stories
- As a user, I want a harnessed change, so that the pipeline can verify it.

## Acceptance Criteria
- [ ] Harness PR is opened.

## Implementation Plan
- Update the fixture file.
`
		if p.oversizedPlan {
			plan += strings.Repeat("oversized implementation detail\n", 8000)
		}
		return &StageResult{Result: plan, Output: plan}, nil
	case "code", "fix":
		file := fmt.Sprintf("harness-%s.txt", stage)
		if err := os.WriteFile(filepath.Join(workDir, file), []byte(stage+"\n"), 0o644); err != nil {
			return nil, err
		}
		if err := gitHarness(workDir, "add", "-A"); err != nil {
			return nil, err
		}
		if err := gitHarness(workDir, "commit", "-m", "harness "+stage); err != nil {
			return nil, err
		}
		if p.push {
			if err := gitHarness(workDir, "push", "-u", "origin", "HEAD"); err != nil {
				return nil, err
			}
			if p.gh != nil {
				p.gh.compareAhead = 1
			}
		}
		return &StageResult{Result: stage + " done", Output: stage + " done"}, nil
	case "review":
		out := `{"all_met":true,"summary":"all criteria met","acceptance_criteria":[{"criterion":"Harness PR is opened.","met":true,"reason":"PR opened"}],"blocking_issues":[],"suggestions":[]}`
		return &StageResult{Result: out, Output: out}, nil
	default:
		return &StageResult{Result: stage + " done", Output: stage + " done"}, nil
	}
}

func stubHarnessProvider(t *testing.T, provider *harnessProvider) func() {
	t.Helper()
	orig := pipeline.RunProviderStageFunc
	pipeline.RunProviderStageFunc = provider.run
	return func() { pipeline.RunProviderStageFunc = orig }
}

type harnessGHCLI struct {
	issues       map[string]*Issue
	nextPR       int
	compareAhead int
	openedPRs    []harnessPR
	prComments   []fakeIssueComment
	readyPRs     map[int]bool
}

type harnessPR struct {
	repo   string
	title  string
	body   string
	head   string
	base   string
	number int
}

func newHarnessGHCLI() *harnessGHCLI {
	h := &harnessGHCLI{
		issues:   map[string]*Issue{},
		nextPR:   1,
		readyPRs: map[int]bool{},
	}
	h.issues["teslashibe/verum#123"] = &Issue{
		Number:  123,
		Title:   "Harness issue",
		Body:    "## User Stories\n- As a user, I want a harnessed change.\n\n## Acceptance Criteria\n- [ ] Harness PR is opened.",
		State:   "OPEN",
		HTMLURL: "https://github.com/teslashibe/verum/issues/123",
		URL:     "https://github.com/teslashibe/verum/issues/123",
		Labels:  []string{ReadyForDevLabel},
		Author:  "octo",
	}
	return h
}

func (h *harnessGHCLI) run(_ context.Context, _ string, args ...string) (string, error) {
	if len(args) >= 4 && args[0] == "issue" && args[1] == "view" {
		number := args[2]
		repo := argAfter(args, "-R")
		issue := h.issues[repo+"#"+number]
		if issue == nil {
			return "", fmt.Errorf("missing issue %s#%s", repo, number)
		}
		return issueViewJSON(issue), nil
	}
	if len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/compare/") {
		out := fmt.Sprintf(`{"ahead_by":%d,"behind_by":0,"status":"ahead","base_commit":{"sha":"base"},"head_commit":{"sha":"head"},"merge_base_commit":{"sha":"base"}}`, h.compareAhead)
		return out, nil
	}
	if len(args) >= 2 && args[0] == "pr" && args[1] == "create" {
		number := h.nextPR
		h.nextPR++
		pr := harnessPR{
			repo:   argAfter(args, "-R"),
			title:  argAfter(args, "--title"),
			body:   argAfter(args, "--body"),
			head:   argAfter(args, "--head"),
			base:   argAfter(args, "--base"),
			number: number,
		}
		h.openedPRs = append(h.openedPRs, pr)
		return fmt.Sprintf("https://github.com/%s/pull/%d\n", pr.repo, number), nil
	}
	if len(args) >= 3 && args[0] == "pr" && args[1] == "diff" {
		return "diff --git a/harness-code.txt b/harness-code.txt\n+code\n", nil
	}
	if len(args) >= 3 && args[0] == "pr" && args[1] == "ready" {
		h.readyPRs[atoiHarness(args[2])] = true
		return "", nil
	}
	if len(args) >= 3 && args[0] == "pr" && args[1] == "comment" {
		h.prComments = append(h.prComments, fakeIssueComment{
			repo:   argAfter(args, "-R"),
			number: atoiHarness(args[2]),
			body:   argAfter(args, "--body"),
		})
		return "", nil
	}
	return "", fmt.Errorf("unexpected gh args: %v", args)
}

func stubHarnessGHCLI(t *testing.T, gh *harnessGHCLI) func() {
	t.Helper()
	orig := gitops.GHRun
	gitops.GHRun = gh.run
	return func() { gitops.GHRun = orig }
}

type harnessGitHub struct {
	issues    map[string]*Issue
	updated   []fakeIssueWrite
	created   []fakeIssueWrite
	comments  []fakeIssueComment
	labels    map[string][]string
	nextIssue int
}

func newHarnessGitHub() *harnessGitHub {
	return &harnessGitHub{issues: map[string]*Issue{}, labels: map[string][]string{}, nextIssue: 500}
}

func (h *harnessGitHub) putIssue(repo string, number int, labels []string) {
	url := fmt.Sprintf("https://github.com/%s/issues/%d", repo, number)
	h.issues[fmt.Sprintf("%s#%d", repo, number)] = &Issue{Number: number, Title: "Harness issue", Body: "body", State: "OPEN", URL: url, HTMLURL: url, Labels: labels}
}

func (h *harnessGitHub) FetchIssue(_ context.Context, repo string, number int) (*Issue, error) {
	issue := h.issues[fmt.Sprintf("%s#%d", repo, number)]
	if issue == nil {
		return nil, fmt.Errorf("missing issue %s#%d", repo, number)
	}
	return issue, nil
}

func (h *harnessGitHub) UpdateIssue(_ context.Context, repo string, number int, title, body string) (*Issue, error) {
	h.updated = append(h.updated, fakeIssueWrite{repo: repo, number: number, title: title, body: body})
	url := fmt.Sprintf("https://github.com/%s/issues/%d", repo, number)
	issue := &Issue{Number: number, Title: title, Body: body, URL: url, HTMLURL: url}
	h.issues[fmt.Sprintf("%s#%d", repo, number)] = issue
	return issue, nil
}

func (h *harnessGitHub) CreateIssue(_ context.Context, repo, title, body string, labels []string) (*Issue, error) {
	h.nextIssue++
	number := h.nextIssue
	url := fmt.Sprintf("https://github.com/%s/issues/%d", repo, number)
	h.created = append(h.created, fakeIssueWrite{repo: repo, number: number, title: title, body: body, labels: labels})
	issue := &Issue{Number: number, Title: title, Body: body, URL: url, HTMLURL: url, Labels: labels}
	h.issues[fmt.Sprintf("%s#%d", repo, number)] = issue
	return issue, nil
}

func (h *harnessGitHub) CommentIssue(_ context.Context, repo string, number int, body string) error {
	h.comments = append(h.comments, fakeIssueComment{repo: repo, number: number, body: body})
	return nil
}

func (h *harnessGitHub) AddIssueLabels(_ context.Context, repo string, number int, labels []string) error {
	key := fmt.Sprintf("%s#%d", repo, number)
	h.labels[key] = append(h.labels[key], labels...)
	if issue := h.issues[key]; issue != nil {
		issue.Labels = append(issue.Labels, labels...)
	}
	return nil
}

func (h *harnessGitHub) hasLabel(repo string, number int, label string) bool {
	for _, got := range h.labels[fmt.Sprintf("%s#%d", repo, number)] {
		if got == label {
			return true
		}
	}
	return false
}

type harnessSlack struct {
	thread  SlackThreadRef
	posts   int
	replies []string
	updates int
}

func (h *harnessSlack) PostParent(IntakeRequest, Workspace) (SlackThreadRef, error) {
	h.posts++
	if h.thread.TeamID == "" {
		h.thread = SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1.1", ParentTS: "1.1"}
	}
	return h.thread, nil
}

func (h *harnessSlack) PostReply(_ SlackThreadRef, text string) error {
	h.replies = append(h.replies, text)
	return nil
}

func (h *harnessSlack) UpdateParent(SlackThreadRef, IntakeState) error {
	h.updates++
	return nil
}

func newHarnessGitRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	repo := filepath.Join(root, "repo")
	t.Cleanup(func() {
		_ = gitHarness(repo, "worktree", "prune")
		removeHarnessTempRoot(root)
	})
	runHarnessCmd(t, root, "git", "init", "--bare", origin)
	runHarnessCmd(t, root, "git", "clone", origin, repo)
	runHarnessCmd(t, repo, "git", "checkout", "-b", "main")
	runHarnessCmd(t, repo, "git", "config", "user.email", "agent@example.com")
	runHarnessCmd(t, repo, "git", "config", "user.name", "Agent Harness")
	runHarnessCmd(t, repo, "git", "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# harness\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHarnessCmd(t, repo, "git", "add", "README.md")
	runHarnessCmd(t, repo, "git", "commit", "-m", "initial")
	runHarnessCmd(t, repo, "git", "push", "-u", "origin", "main")
	return repo
}

func removeHarnessTempRoot(root string) {
	for i := 0; i < 20; i++ {
		if err := os.RemoveAll(root); err == nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func gitHarness(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func runHarnessCmd(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, string(out))
	}
}

func waitHarnessPipeline(t *testing.T, store harnessPipelineStore, id string) *PipelineState {
	t.Helper()
	// Block on the pipeline goroutine's actual exit (done channel) rather than
	// polling observable terminal state. This establishes a happens-before edge
	// so every write the goroutine made — including the fake I/O doubles and the
	// deferred worktree removal — is published before the test reads them or its
	// deferred stub-restores swap the shared globals (#190).
	done, ok := store.Done(id)
	if !ok {
		t.Fatalf("pipeline %s not found in store", id)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		state, _ := store.Get(id)
		t.Fatalf("pipeline %s did not finish: %#v", id, state)
	}
	state, ok := store.Get(id)
	if !ok {
		t.Fatalf("pipeline %s not found after completion", id)
	}
	if !harnessWorktreeRemoved(state) {
		t.Fatalf("pipeline %s finished but worktree cleanup did not complete: %#v", id, state)
	}
	return state
}

func harnessWorktreeParent(t *testing.T) string {
	t.Helper()
	parent := filepath.Join(t.TempDir(), "worktrees")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	return parent
}

func harnessWorktreeRemoved(state *PipelineState) bool {
	if state == nil || state.WorktreePath == "" {
		return true
	}
	if _, err := os.Stat(state.WorktreePath); os.IsNotExist(err) {
		return true
	}
	return false
}

func harnessPipelinePayload(t *testing.T, pipelineID string, command PipelineCommand, actionID, text string) []byte {
	t.Helper()
	value, err := json.Marshal(map[string]any{
		"pipeline_id": pipelineID,
		"command":     string(command),
		"action_id":   actionID,
		"text":        text,
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"type":    "block_actions",
		"team":    map[string]any{"id": "T123"},
		"user":    map[string]any{"id": "U123"},
		"channel": map[string]any{"id": "C123"},
		"message": map[string]any{"ts": "1710000000.000100", "thread_ts": "1710000000.000100"},
		"actions": []map[string]any{{
			"action_id": actionID + "_button",
			"value":     string(value),
		}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return []byte("payload=" + url.QueryEscape(string(raw)))
}

func httptestRequest(t *testing.T, method, target string, body []byte) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, "http://127.0.0.1"+target, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	return req
}

type harnessResponseWriter struct {
	header http.Header
	status int
	body   strings.Builder
}

func (w *harnessResponseWriter) Header() http.Header {
	return w.header
}

func (w *harnessResponseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(data)
}

func (w *harnessResponseWriter) WriteHeader(status int) {
	w.status = status
}

func issueViewJSON(issue *Issue) string {
	labels := make([]map[string]string, 0, len(issue.Labels))
	for _, label := range issue.Labels {
		labels = append(labels, map[string]string{"name": label})
	}
	body, _ := json.Marshal(map[string]any{
		"number": issue.Number,
		"title":  issue.Title,
		"body":   issue.Body,
		"state":  issue.State,
		"url":    issue.URL,
		"labels": labels,
		"author": map[string]string{"login": firstNonEmpty(issue.Author, "octo")},
	})
	return string(body)
}

func argAfter(args []string, key string) string {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == key {
			return args[i+1]
		}
	}
	return ""
}

func atoiHarness(value string) int {
	var n int
	_, _ = fmt.Sscanf(value, "%d", &n)
	return n
}

func repoListWithout(impacts []RepoImpact, primary string) []string {
	var repos []string
	for _, impact := range impacts {
		repo := strings.TrimSpace(impact.Repo)
		if repo != "" && repo != primary && !stringInSlice(repos, repo) {
			repos = append(repos, repo)
		}
	}
	return repos
}

var _ HandoffGitHubClient = (*harnessGitHub)(nil)
var _ ScopedTicketGitHubClient = (*harnessGitHub)(nil)
var _ SlackIntakeClient = (*harnessSlack)(nil)
