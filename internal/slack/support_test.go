package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

// The helpers below are ported from the core package's *_test.go fixtures so the
// moved Slack transport tests can exercise the same behavior without depending on
// unexported core test symbols. Core references are qualified with pipeline.

const githubMarkdownBodyCap = 60000

func stringInSlice(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), want) {
			return true
		}
	}
	return false
}

func intakeStateID(repo string, issueNumber int) string {
	return fmt.Sprintf("intake-%s-%d", strings.NewReplacer("/", "-").Replace(strings.TrimSpace(repo)), issueNumber)
}

func workspaceCandidateRepos(w *Workspace) []string {
	if w == nil {
		return nil
	}
	repos := append([]string{strings.TrimSpace(w.PrimaryRepo)}, w.DependencyRepos...)
	repos = nonEmptyStrings(repos)
	sort.Strings(repos)
	return repos
}

func scopeGraphInputFromDraft(state *IntakeState, workspace Workspace, draft ScopedTicketDraft, ticket TicketRef) pipeline.ScopeGraphInput {
	return pipeline.ScopeGraphInput{
		AppKey:           firstNonEmpty(draft.App, workspace.ID, state.AppKey),
		SourceIssue:      draft.SourceIssue,
		ScopedTicket:     ticket,
		Summary:          draft.Summary,
		UserStories:      draft.UserStories,
		Acceptance:       draft.Acceptance,
		TechnicalScope:   draft.TechnicalScope,
		RepoImpacts:      draft.RepoImpacts,
		ExecutionGraph:   draft.ExecutionGraph,
		VerificationPlan: draft.VerificationPlan,
		KnownRepos:       workspaceCandidateRepos(&workspace),
	}
}

func populateScopedTicketGraph(state *IntakeState, workspace Workspace, draft ScopedTicketDraft, ticket TicketRef) error {
	graph, packets, err := BuildScopeGraph(scopeGraphInputFromDraft(state, workspace, draft, ticket))
	if err != nil {
		return fmt.Errorf("scoped ticket: %w", err)
	}
	state.StructuredGraph = graph
	state.ScopePackets = packets
	return nil
}

// ---- shared fake GitHub issue write/comment records ----

type fakeIssueWrite struct {
	repo   string
	number int
	title  string
	body   string
	labels []string
}

type fakeIssueComment struct {
	repo   string
	number int
	body   string
}

func fakeCommentsContain(comments []fakeIssueComment, text string) bool {
	for _, comment := range comments {
		if strings.Contains(comment.body, text) {
			return true
		}
	}
	return false
}

// ---- scoped ticket fixtures (ported from scoped_ticket_test.go) ----

func scopedTicketDraftFixture() ScopedTicketDraft {
	return ScopedTicketDraft{
		Title:          "Checkout renewal scoped implementation",
		SourceIssue:    TicketRef{Repo: "teslashibe/verum", IssueNumber: 123, URL: "https://github.com/teslashibe/verum/issues/123"},
		SourceIssueURL: "https://github.com/teslashibe/verum/issues/123",
		SlackThreadURL: "https://example.slack.com/archives/C123/p1710000000000100",
		App:            "verum",
		IntakeStateID:  "intake-teslashibe-verum-123",
		Summary:        "Renewal checkout currently fails after subscription refresh. The implementation should refresh entitlement state before checkout completes.",
		BeforeAfter: []BeforeAfterRow{{
			Area:   "Renewal checkout",
			Before: "Fails after subscription renewal",
			After:  "Completes with refreshed entitlement",
		}},
		UserStories: []string{"As a subscriber, I want renewal checkout to complete, so that I can keep using Verum."},
		Acceptance:  []string{"Renewal checkout succeeds for active subscriptions."},
		TechnicalScope: []string{
			"Update checkout renewal entitlement refresh.",
			"Add regression coverage for renewed subscriptions.",
		},
		RepoImpacts: []RepoImpact{
			{
				Repo:         "teslashibe/shared-packages",
				Role:         "dependency",
				ChangeType:   "shared_package",
				OwnerRole:    IntakeRoleMaintainer,
				Verification: "go test ./...",
			},
			{
				Repo:       "teslashibe/verum",
				Role:       "primary",
				ChangeType: "app",
				OwnerRole:  IntakeRoleMaintainer,
				DependsOn:  "teslashibe/shared-packages",
			},
		},
		ExecutionGraph:   []GraphEdge{{From: "teslashibe/shared-packages", To: "teslashibe/verum"}},
		OutOfScope:       []string{"Billing provider migration."},
		VerificationPlan: []string{"go test ./...", "Manual renewal checkout in staging."},
		Risks: []ScopedTicketRisk{{
			Risk:       "Entitlement cache remains stale",
			Impact:     "Users may still be blocked",
			Mitigation: "Add integration coverage around renewal refresh",
		}},
		OriginalReport: "Original issue details and Cursor notes.",
	}
}

func scopedTicketStateFixture(status string) *IntakeState {
	now := time.Date(2026, 6, 22, 11, 0, 0, 0, time.UTC)
	return &IntakeState{
		ID:             "intake-teslashibe-verum-123",
		SourceRepo:     "teslashibe/verum",
		SourceIssue:    123,
		SourceIssueURL: "https://github.com/teslashibe/verum/issues/123",
		SourceTitle:    "Checkout renewal fails",
		AppKey:         "verum",
		Status:         status,
		Version:        1,
		Slack: SlackThreadRef{
			TeamID:    "T123",
			ChannelID: "C123",
			ThreadTS:  "1710000000.000100",
			Permalink: "https://example.slack.com/archives/C123/p1710000000000100",
		},
		RepoImpacts: []RepoImpact{{
			Repo:      "teslashibe/verum",
			Role:      "primary",
			OwnerRole: IntakeRoleMaintainer,
		}},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func workspaceFixture(mode string) Workspace {
	return Workspace{
		ID:               "verum",
		DisplayName:      "Verum",
		SlackChannel:     "#verum-intake",
		PrimaryRepo:      "teslashibe/verum",
		DependencyRepos:  []string{"teslashibe/shared-packages"},
		DefaultAgentRole: IntakeRoleScopingAgent,
		Roles: map[string][]string{
			IntakeRoleScopingAgent:   {"codex"},
			"approver":               {"maintainer"},
			IntakeRolePipelineRunner: {"maintainer"},
		},
		Ticket:   WorkspaceTicketRouting{Mode: mode},
		Pipeline: WorkspacePipelineDefaults{Provider: ProviderCodex, BaseBranch: "main", MaxReviewIterations: 3},
	}
}

type fakeScopedTicketGitHub struct {
	updated      []fakeIssueWrite
	created      []fakeIssueWrite
	comments     []fakeIssueComment
	labels       map[string][]string
	createNumber int
	createURL    string
}

func (f *fakeScopedTicketGitHub) UpdateIssue(_ context.Context, repo string, number int, title, body string) (*Issue, error) {
	f.updated = append(f.updated, fakeIssueWrite{repo: repo, number: number, title: title, body: body})
	return &Issue{Number: number, Title: title, Body: body, HTMLURL: "https://github.com/" + repo + "/issues/123", URL: "https://github.com/" + repo + "/issues/123"}, nil
}

func (f *fakeScopedTicketGitHub) CreateIssue(_ context.Context, repo, title, body string, labels []string) (*Issue, error) {
	number := f.createNumber
	if number == 0 {
		number = 456
	}
	url := f.createURL
	if url == "" {
		url = "https://github.com/" + repo + "/issues/456"
	}
	f.created = append(f.created, fakeIssueWrite{repo: repo, number: number, title: title, body: body, labels: labels})
	return &Issue{Number: number, Title: title, Body: body, HTMLURL: url, URL: url, Labels: labels}, nil
}

func (f *fakeScopedTicketGitHub) CommentIssue(_ context.Context, repo string, number int, body string) error {
	f.comments = append(f.comments, fakeIssueComment{repo: repo, number: number, body: body})
	return nil
}

func (f *fakeScopedTicketGitHub) AddIssueLabels(_ context.Context, repo string, number int, labels []string) error {
	if f.labels == nil {
		f.labels = map[string][]string{}
	}
	key := fmt.Sprintf("%s#%d", repo, number)
	f.labels[key] = append(f.labels[key], labels...)
	return nil
}

func (f *fakeScopedTicketGitHub) hasLabel(repo string, number int, label string) bool {
	key := fmt.Sprintf("%s#%d", repo, number)
	for _, got := range f.labels[key] {
		if got == label {
			return true
		}
	}
	return false
}

// ---- handoff fixtures (ported from handoff_start_test.go) ----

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

// ---- issue discovery fixtures (ported from issue_discovery_test.go) ----

type fakeIssueDiscoveryGitHub struct {
	issues        map[string][]DashboardIssue
	issuesByLabel map[string]map[string][]DashboardIssue
	errs          map[string]error
	calls         int
}

func (f *fakeIssueDiscoveryGitHub) ListQueuedIssues(_ context.Context, repo string, opts pipeline.IssueListOptions) ([]DashboardIssue, error) {
	f.calls++
	if err := f.errs[repo]; err != nil {
		return nil, err
	}
	if f.issuesByLabel != nil && len(opts.Labels) > 0 {
		return append([]DashboardIssue(nil), f.issuesByLabel[repo][opts.Labels[0]]...), nil
	}
	return append([]DashboardIssue(nil), f.issues[repo]...), nil
}

func (f *fakeIssueDiscoveryGitHub) FetchIssue(_ context.Context, repo string, number int) (*Issue, error) {
	for _, issue := range f.issues[repo] {
		if issue.Number == number {
			return &Issue{Number: issue.Number, Title: issue.Title, HTMLURL: issue.URL, Labels: issue.Labels}, nil
		}
	}
	return &Issue{Number: number, Title: "Fetched", HTMLURL: "https://github.com/" + repo + "/issues/1"}, nil
}

func oneWorkspaceRegistry() *WorkspaceRegistry {
	return &WorkspaceRegistry{Workspaces: []Workspace{{
		ID:               "verum",
		DisplayName:      "Verum",
		SlackChannel:     "#verum-intake",
		PrimaryRepo:      "teslashibe/verum",
		DefaultAgentRole: IntakeRoleScopingAgent,
		Roles: map[string][]string{
			IntakeRoleScopingAgent:   {"codex"},
			"approver":               {"maintainer"},
			IntakeRolePipelineRunner: {"maintainer"},
		},
		Pipeline: WorkspacePipelineDefaults{Provider: ProviderCodex, BaseBranch: "main", MaxReviewIterations: 3},
	}}}
}

// ---- pipeline command fixtures (ported from pipeline_commands_test.go) ----

func pipelineCommandTestState(status, stage string) *PipelineState {
	return &PipelineState{
		ID:       "agent-pipe-codex-26",
		Repo:     "teslashibe/agent-pipeline-go",
		Issue:    26,
		Status:   status,
		Stage:    stage,
		Version:  1,
		PRNumber: 12,
		PRURL:    "https://github.com/teslashibe/agent-pipeline-go/pull/12",
		Review:   &pipeline.ReviewVerdict{AllMet: true, Summary: "all criteria met"},
		Checks:   &PipelineCheckSummary{Status: "passed", Passed: true},
	}
}

// ---- slack intake fixtures (ported from slack_intake_test.go / intake_service_test.go) ----

func readSlackFixturePayloads(t *testing.T) []map[string]any {
	t.Helper()
	data, err := os.ReadFile("testdata/slack/actions.json")
	if err != nil {
		t.Fatalf("ReadFile fixture: %v", err)
	}
	var payloads []map[string]any
	if err := json.Unmarshal(data, &payloads); err != nil {
		t.Fatalf("Unmarshal fixture: %v", err)
	}
	return payloads
}

type fakeSlackIntakeClient struct {
	thread  SlackThreadRef
	posts   int
	replies []string
}

func (f *fakeSlackIntakeClient) PostParent(IntakeRequest, Workspace) (SlackThreadRef, error) {
	f.posts++
	return f.thread, nil
}

func (f *fakeSlackIntakeClient) PostReply(_ SlackThreadRef, text string) error {
	f.replies = append(f.replies, text)
	return nil
}

func (f *fakeSlackIntakeClient) UpdateParent(SlackThreadRef, IntakeState) error {
	return nil
}
