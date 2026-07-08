package pipeline

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHandoffServiceStartApprovedScopedTicket(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	state := handoffStateFixture(t, IntakeStatusApprovedForDev)
	gh := &fakeHandoffGitHub{issues: map[string]*Issue{
		"teslashibe/verum#123": {Number: 123, Labels: []string{ScopedTicketLabel, ReadyForDevLabel}},
	}}
	starter := &fakePipelineStarter{ids: []string{"pipe-shared", "pipe-verum"}}
	slack := &fakeHandoffSlack{}
	service := HandoffService{
		GitHub:       gh,
		Slack:        slack,
		Store:        store,
		Starter:      starter,
		Presentation: SlackPresentationConfig{Roles: map[string]SlackPresentationIdentity{IntakeRolePipelineRunner: {DisplayName: "Pipeline Cat"}}},
		Now:          func() time.Time { return time.Date(2026, 6, 22, 13, 0, 0, 0, time.UTC) },
	}

	result, err := service.Start(context.Background(), state, handoffInputFixture(false))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if result.Command.State != IntakeStatusHandedOff || state.Status != IntakeStatusHandedOff {
		t.Fatalf("state = result %q persisted %q, want handed_off", result.Command.State, state.Status)
	}
	if got, want := result.PipelineIDs, []string{"pipe-shared"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("PipelineIDs = %#v, want %#v", got, want)
	}
	if len(starter.configs) != 1 || starter.configs[0].Repo != "teslashibe/shared-packages" {
		t.Fatalf("starter configs = %#v", starter.configs)
	}
	if starter.configs[0].Provider != ProviderCodex || starter.configs[0].IssueNumber != 456 || starter.configs[0].RepoDir != "/tmp/repo" {
		t.Fatalf("starter config[0] = %#v", starter.configs[0])
	}
	if starter.configs[0].Slack.ThreadTS != state.Slack.ThreadTS || starter.configs[0].Slack.ChannelID != state.Slack.ChannelID {
		t.Fatalf("starter config Slack = %#v, want issue thread %#v", starter.configs[0].Slack, state.Slack)
	}
	if len(state.Handoffs) != 3 || state.Handoffs[0].PipelineID != "pipe-shared" || state.Handoffs[1].PipelineID != "" || state.Handoffs[2].NodeID != OrchestrationVerificationNodeID {
		t.Fatalf("handoffs = %#v", state.Handoffs)
	}
	if state.Orchestration == nil || len(state.Orchestration.Nodes) != 3 || state.Orchestration.Nodes[0].Status != OrchestrationNodeRunning || state.Orchestration.Nodes[1].Status != OrchestrationNodePending {
		t.Fatalf("orchestration = %#v", state.Orchestration)
	}
	if len(gh.created) != 1 || gh.created[0].repo != "teslashibe/shared-packages" {
		t.Fatalf("created child issues = %#v", gh.created)
	}
	if len(state.AuditEvents) < 4 || state.AuditEvents[1].PipelineID != "pipe-shared" {
		t.Fatalf("AuditEvents = %#v", state.AuditEvents)
	}
	if !gh.hasLabel("teslashibe/verum", 123, HandedOffLabel) {
		t.Fatalf("labels = %#v, want handed-off label", gh.labels)
	}
	if !fakeCommentsContain(gh.comments, "pipe-shared") {
		t.Fatalf("comments = %#v", gh.comments)
	}
	if len(slack.replies) != 1 || !strings.Contains(slack.replies[0], "Pipeline Cat") || strings.Contains(slack.replies[0], "pipe-shared") || slack.updated == 0 || slack.identity.DisplayName != "Pipeline Cat" {
		t.Fatalf("slack replies = %#v updated=%d identity=%#v", slack.replies, slack.updated, slack.identity)
	}
	got, ok := store.ReadState(state.ID)
	if !ok || got.Status != IntakeStatusHandedOff || len(got.Handoffs) != 3 || got.Orchestration == nil {
		t.Fatalf("persisted state = %#v ok=%v", got, ok)
	}
}

func TestHandoffServiceDryRunValidatesWithoutStartingPipeline(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	state := handoffStateFixture(t, IntakeStatusApprovedForDev)
	gh := &fakeHandoffGitHub{issues: map[string]*Issue{
		"teslashibe/verum#123": {Number: 123, Labels: []string{ReadyForDevLabel}},
	}}
	starter := &fakePipelineStarter{}
	service := HandoffService{
		GitHub:  gh,
		Store:   store,
		Starter: starter,
		Now:     func() time.Time { return time.Date(2026, 6, 22, 13, 0, 0, 0, time.UTC) },
	}

	result, err := service.Start(context.Background(), state, handoffInputFixture(true))
	if err != nil {
		t.Fatalf("Start dry run: %v", err)
	}
	if !result.DryRun || len(result.Configs) != 2 {
		t.Fatalf("result = %#v", result)
	}
	if state.Status != IntakeStatusApprovedForDev || result.Command.State != IntakeStatusApprovedForDev {
		t.Fatalf("state = result %q persisted %q, want approved_for_dev", result.Command.State, state.Status)
	}
	if len(starter.configs) != 0 {
		t.Fatalf("starter called during dry run: %#v", starter.configs)
	}
	if len(gh.comments) != 0 || len(gh.labels) != 0 {
		t.Fatalf("github writes during dry run: comments=%#v labels=%#v", gh.comments, gh.labels)
	}
	if len(state.Handoffs) != 2 || !state.Handoffs[0].DryRun || state.Handoffs[0].PipelineID != "" {
		t.Fatalf("dry-run handoffs = %#v", state.Handoffs)
	}
	if len(state.AuditEvents) != 1 || state.AuditEvents[0].Action != "handoff_dry_run" {
		t.Fatalf("AuditEvents = %#v", state.AuditEvents)
	}
}

func TestHandoffServiceBlocksRawAndUnapprovedStates(t *testing.T) {
	t.Parallel()

	statuses := []string{
		IntakeStatusReported,
		IntakeStatusEnriched,
		IntakeStatusScoping,
		IntakeStatusScopedTicket,
		IntakeStatusPaused,
	}
	for _, status := range statuses {
		status := status
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			state := handoffStateFixture(t, status)
			service := HandoffService{
				GitHub: &fakeHandoffGitHub{issues: map[string]*Issue{
					"teslashibe/verum#123": {Number: 123, Labels: []string{ReadyForDevLabel}},
				}},
				Starter: &fakePipelineStarter{},
			}
			_, err := service.Start(context.Background(), state, handoffInputFixture(false))
			if err == nil || !strings.Contains(err.Error(), "not allowed from state") {
				t.Fatalf("error = %v, want state gate", err)
			}
		})
	}
}

func TestHandoffServiceBlocksMissingScopedTicketScopePacketAndReadyLabel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(*IntakeState)
		labels  []string
		wantErr string
	}{
		{
			name:    "missing scoped ticket",
			mutate:  func(st *IntakeState) { st.ScopedTicket = nil },
			labels:  []string{ReadyForDevLabel},
			wantErr: "scoped ticket is required",
		},
		{
			name:    "missing scope packet",
			mutate:  func(st *IntakeState) { st.ScopePackets = nil },
			labels:  []string{ReadyForDevLabel},
			wantErr: "scope packet is required",
		},
		{
			name:    "missing ready label",
			mutate:  func(st *IntakeState) {},
			labels:  []string{ScopedTicketLabel},
			wantErr: ReadyForDevLabel,
		},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := handoffStateFixture(t, IntakeStatusApprovedForDev)
			tc.mutate(state)
			service := HandoffService{
				GitHub: &fakeHandoffGitHub{issues: map[string]*Issue{
					"teslashibe/verum#123": {Number: 123, Labels: tc.labels},
				}},
				Starter: &fakePipelineStarter{},
			}
			_, err := service.Start(context.Background(), state, handoffInputFixture(false))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestHandoffServiceDuplicateActionReturnsExistingPipelineIDs(t *testing.T) {
	t.Parallel()

	state := handoffStateFixture(t, IntakeStatusHandedOff)
	state.ProcessedActions = map[string]IntakeCommandResult{
		"act_run": {ActionID: "act_run", Command: IntakeCommandRunPipeline, Status: "handled", State: IntakeStatusHandedOff},
	}
	state.Handoffs = []HandoffRecord{{ActionID: "act_run", PipelineID: "pipe-1"}}
	service := HandoffService{Starter: &fakePipelineStarter{}}
	result, err := service.Start(context.Background(), state, handoffInputFixture(false))
	if err != nil {
		t.Fatalf("Start duplicate: %v", err)
	}
	if result.Command.Status != "duplicate" || len(result.PipelineIDs) != 1 || result.PipelineIDs[0] != "pipe-1" {
		t.Fatalf("duplicate result = %#v", result)
	}
}

func TestHandoffServiceResolvesFeatureBranch(t *testing.T) {
	t.Parallel()

	newService := func(t *testing.T, starter *fakePipelineStarter, labels []string) (HandoffService, *IntakeState) {
		t.Helper()
		store := NewIntakeDiskStoreAt(t.TempDir())
		state := handoffStateFixture(t, IntakeStatusApprovedForDev)
		gh := &fakeHandoffGitHub{issues: map[string]*Issue{
			"teslashibe/verum#123": {Number: 123, Labels: labels},
		}}
		return HandoffService{
			GitHub:  gh,
			Store:   store,
			Starter: starter,
			Now:     func() time.Time { return time.Date(2026, 6, 22, 13, 0, 0, 0, time.UTC) },
		}, state
	}

	featureInput := func(dryRun bool, key string) HandoffInput {
		in := handoffInputFixture(dryRun)
		ws := workspaceFixture(WorkspaceTicketModeUpdateSource)
		ws.Pipeline.FeatureBranches = map[string]string{"agent-harness-v1": "feature/agent-harness-v1"}
		in.Workspace = ptrWorkspace(ws)
		in.FeatureBranchKey = key
		return in
	}

	t.Run("dry run resolves feature branch", func(t *testing.T) {
		t.Parallel()
		service, state := newService(t, &fakePipelineStarter{}, []string{ReadyForDevLabel})
		result, err := service.Start(context.Background(), state, featureInput(true, "agent-harness-v1"))
		if err != nil {
			t.Fatalf("Start dry run: %v", err)
		}
		if len(result.Configs) == 0 {
			t.Fatal("no configs produced")
		}
		for _, cfg := range result.Configs {
			if cfg.BaseBranch != "feature/agent-harness-v1" {
				t.Fatalf("BaseBranch = %q, want feature/agent-harness-v1", cfg.BaseBranch)
			}
		}
	})

	t.Run("live path resolves feature branch", func(t *testing.T) {
		t.Parallel()
		starter := &fakePipelineStarter{}
		service, state := newService(t, starter, []string{ScopedTicketLabel, ReadyForDevLabel})
		if _, err := service.Start(context.Background(), state, featureInput(false, "agent-harness-v1")); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if len(starter.configs) == 0 {
			t.Fatal("starter not called")
		}
		if starter.configs[0].BaseBranch != "feature/agent-harness-v1" {
			t.Fatalf("BaseBranch = %q, want feature/agent-harness-v1", starter.configs[0].BaseBranch)
		}
	})

	t.Run("unknown key errors", func(t *testing.T) {
		t.Parallel()
		service, state := newService(t, &fakePipelineStarter{}, []string{ReadyForDevLabel})
		_, err := service.Start(context.Background(), state, featureInput(true, "nope"))
		if err == nil || !strings.Contains(err.Error(), "unknown feature_branch key") {
			t.Fatalf("error = %v, want unknown feature_branch key", err)
		}
	})

	t.Run("no key falls back to base branch", func(t *testing.T) {
		t.Parallel()
		service, state := newService(t, &fakePipelineStarter{}, []string{ReadyForDevLabel})
		result, err := service.Start(context.Background(), state, featureInput(true, ""))
		if err != nil {
			t.Fatalf("Start dry run: %v", err)
		}
		for _, cfg := range result.Configs {
			if cfg.BaseBranch != "main" {
				t.Fatalf("BaseBranch = %q, want main", cfg.BaseBranch)
			}
		}
	})
}

func handoffStateFixture(t *testing.T, status string) *IntakeState {
	t.Helper()
	state := scopedTicketStateFixture(status)
	state.ScopedTicket = &TicketRef{Repo: "teslashibe/verum", IssueNumber: 123, URL: "https://github.com/teslashibe/verum/issues/123"}
	if err := populateScopedTicketGraph(state, workspaceFixture(WorkspaceTicketModeUpdateSource), scopedTicketDraftFixture(), *state.ScopedTicket); err != nil {
		t.Fatalf("populateScopedTicketGraph: %v", err)
	}
	state.Version = 5
	return state
}

func handoffInputFixture(dryRun bool) HandoffInput {
	return HandoffInput{
		ActionID:                  "act_run",
		Actor:                     SlackActor{SlackUserID: "U123", GitHubLogin: "octo", Roles: []string{IntakeRolePipelineRunner}},
		Body:                      "handoff",
		Workspace:                 ptrWorkspace(workspaceFixture(WorkspaceTicketModeUpdateSource)),
		DryRun:                    dryRun,
		RepoDir:                   "/tmp/repo",
		WorktreeParent:            "/tmp/worktrees",
		RulesDir:                  "/tmp/rules",
		InjectAll:                 true,
		AutoCommitProviderChanges: true,
	}
}

func ptrWorkspace(w Workspace) *Workspace {
	return &w
}

type fakePipelineStarter struct {
	mu      sync.Mutex
	ids     []string
	configs []PipelineConfig
}

func (f *fakePipelineStarter) StartPipeline(_ context.Context, cfg PipelineConfig) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configs = append(f.configs, cfg)
	if len(f.ids) >= len(f.configs) {
		return f.ids[len(f.configs)-1], nil
	}
	return fmt.Sprintf("pipe-%d", len(f.configs)), nil
}

type fakeHandoffGitHub struct {
	issues    map[string]*Issue
	created   []fakeIssueWrite
	comments  []fakeIssueComment
	labels    map[string][]string
	nextIssue int
}

func (f *fakeHandoffGitHub) FetchIssue(_ context.Context, repo string, number int) (*Issue, error) {
	issue, ok := f.issues[fmt.Sprintf("%s#%d", repo, number)]
	if !ok {
		return nil, fmt.Errorf("missing issue")
	}
	return issue, nil
}

func (f *fakeHandoffGitHub) CommentIssue(_ context.Context, repo string, number int, body string) error {
	f.comments = append(f.comments, fakeIssueComment{repo: repo, number: number, body: body})
	return nil
}

func (f *fakeHandoffGitHub) CreateIssue(_ context.Context, repo, title, body string, labels []string) (*Issue, error) {
	f.nextIssue++
	number := f.nextIssue
	if number == 1 {
		number = 456
		f.nextIssue = 456
	}
	url := fmt.Sprintf("https://github.com/%s/issues/%d", repo, number)
	f.created = append(f.created, fakeIssueWrite{repo: repo, number: number, title: title, body: body, labels: labels})
	if f.issues == nil {
		f.issues = map[string]*Issue{}
	}
	issue := &Issue{Number: number, Title: title, Body: body, URL: url, HTMLURL: url, Labels: labels}
	f.issues[fmt.Sprintf("%s#%d", repo, number)] = issue
	return issue, nil
}

func (f *fakeHandoffGitHub) AddIssueLabels(_ context.Context, repo string, number int, labels []string) error {
	if f.labels == nil {
		f.labels = map[string][]string{}
	}
	f.labels[fmt.Sprintf("%s#%d", repo, number)] = append(f.labels[fmt.Sprintf("%s#%d", repo, number)], labels...)
	return nil
}

func (f *fakeHandoffGitHub) hasLabel(repo string, number int, label string) bool {
	for _, got := range f.labels[fmt.Sprintf("%s#%d", repo, number)] {
		if got == label {
			return true
		}
	}
	return false
}

func fakeCommentsContain(comments []fakeIssueComment, text string) bool {
	for _, comment := range comments {
		if strings.Contains(comment.body, text) {
			return true
		}
	}
	return false
}

type fakeHandoffSlack struct {
	replies  []string
	updated  int
	identity SlackPresentationIdentity
}

func (f *fakeHandoffSlack) PostParent(IntakeRequest, Workspace) (SlackThreadRef, error) {
	return SlackThreadRef{}, nil
}

func (f *fakeHandoffSlack) PostReply(_ SlackThreadRef, text string) error {
	f.replies = append(f.replies, text)
	return nil
}

func (f *fakeHandoffSlack) UpdateParent(_ SlackThreadRef, _ IntakeState) error {
	f.updated++
	return nil
}

func (f *fakeHandoffSlack) PostPersonaPipelineReply(_ SlackThreadRef, text string, identity SlackPresentationIdentity) error {
	f.identity = identity
	f.replies = append(f.replies, text)
	return nil
}
