package pipeline

import "time"

const (
	IntakeStatusReported       = "reported"
	IntakeStatusEnriched       = "enriched"
	IntakeStatusScoping        = "scoping"
	IntakeStatusScopedTicket   = "scoped_ticket"
	IntakeStatusApprovedForDev = "approved_for_dev"
	IntakeStatusHandedOff      = "handed_off"
	IntakeStatusPaused         = "paused"
	IntakeStatusBlocked        = "intake_blocked"
)

// IntakeState is the persisted state for one GitHub issue's pre-pipeline
// scoping flow. Slack is only a presentation adapter; state names and commands
// stay provider-neutral.
type IntakeState struct {
	ID                   string                         `json:"id"`
	SourceRepo           string                         `json:"source_repo"`
	SourceIssue          int                            `json:"source_issue"`
	SourceIssueURL       string                         `json:"source_issue_url,omitempty"`
	SourceTitle          string                         `json:"source_title,omitempty"`
	IntakeIdempotencyKey string                         `json:"intake_idempotency_key,omitempty"`
	AppKey               string                         `json:"app_key"`
	Status               string                         `json:"status"`
	PreviousStatus       string                         `json:"previous_status,omitempty"`
	Version              int                            `json:"version"`
	Slack                SlackThreadRef                 `json:"slack"`
	ScopedTicket         *TicketRef                     `json:"scoped_ticket,omitempty"`
	RepoImpacts          []RepoImpact                   `json:"repo_impacts,omitempty"`
	ExecutionGraph       []GraphEdge                    `json:"execution_graph,omitempty"`
	StructuredGraph      *ExecutionGraph                `json:"structured_graph,omitempty"`
	ScopePackets         []ScopePacket                  `json:"scope_packets,omitempty"`
	Handoffs             []HandoffRecord                `json:"handoffs,omitempty"`
	Orchestration        *OrchestrationState            `json:"orchestration,omitempty"`
	AuditEvents          []AuditEvent                   `json:"audit_events,omitempty"`
	ProcessedActions     map[string]IntakeCommandResult `json:"processed_actions,omitempty"`
	CreatedAt            time.Time                      `json:"created_at"`
	UpdatedAt            time.Time                      `json:"updated_at"`
}

// SlackThreadRef stores stable Slack identifiers needed to resume and audit a
// thread. It intentionally excludes tokens, display names, and other secrets.
type SlackThreadRef struct {
	TeamID       string `json:"team_id,omitempty"`
	ChannelID    string `json:"channel_id,omitempty"`
	ChannelName  string `json:"channel_name,omitempty"`
	ParentTS     string `json:"parent_ts,omitempty"`
	ThreadTS     string `json:"thread_ts,omitempty"`
	Permalink    string `json:"permalink,omitempty"`
	LastActionID string `json:"last_action_id,omitempty"`
}

type TicketRef struct {
	Repo        string `json:"repo"`
	IssueNumber int    `json:"issue_number"`
	URL         string `json:"url,omitempty"`
}

type HandoffRecord struct {
	ActionID   string         `json:"action_id"`
	PipelineID string         `json:"pipeline_id,omitempty"`
	Repo       string         `json:"repo"`
	Issue      int            `json:"issue"`
	Provider   Provider       `json:"provider,omitempty"`
	NodeID     string         `json:"node_id,omitempty"`
	DryRun     bool           `json:"dry_run,omitempty"`
	StartedAt  time.Time      `json:"started_at"`
	Scope      ScopePacket    `json:"scope"`
	Config     PipelineConfig `json:"config"`
}

const (
	OrchestrationStatusPending   = "pending"
	OrchestrationStatusRunning   = "running"
	OrchestrationStatusCompleted = "completed"
	OrchestrationStatusBlocked   = "blocked"
	OrchestrationStatusFailed    = "failed"
)

const (
	OrchestrationNodePending   = "pending"
	OrchestrationNodeRunning   = "running"
	OrchestrationNodeCompleted = "completed"
	OrchestrationNodeBlocked   = "blocked"
	OrchestrationNodeFailed    = "failed"
)

const OrchestrationVerificationNodeID = "integration-verification"

// OrchestrationState is the persisted parent run ledger for one scoped ticket.
// It records child issues, child pipeline IDs, PRs, dependency status, and the
// planned merge/release order without changing the child PipelineState schema.
type OrchestrationState struct {
	ID             string              `json:"id"`
	ActionID       string              `json:"action_id"`
	Status         string              `json:"status"`
	SourceIssue    TicketRef           `json:"source_issue"`
	ScopedTicket   TicketRef           `json:"scoped_ticket"`
	MergeOrder     []string            `json:"merge_order,omitempty"`
	ReleaseOrder   []string            `json:"release_order,omitempty"`
	Verification   []VerificationGate  `json:"verification,omitempty"`
	Nodes          []OrchestrationNode `json:"nodes"`
	StartedAt      time.Time           `json:"started_at"`
	UpdatedAt      time.Time           `json:"updated_at"`
	CompletedAt    *time.Time          `json:"completed_at,omitempty"`
	BlockingReason string              `json:"blocking_reason,omitempty"`
}

type OrchestrationNode struct {
	NodeID       string         `json:"node_id"`
	Repo         string         `json:"repo"`
	Role         string         `json:"role,omitempty"`
	ChangeType   string         `json:"change_type,omitempty"`
	Status       string         `json:"status"`
	Dependencies []string       `json:"dependencies,omitempty"`
	Issue        TicketRef      `json:"issue"`
	PipelineID   string         `json:"pipeline_id,omitempty"`
	PRNumber     int            `json:"pr_number,omitempty"`
	PRURL        string         `json:"pr_url,omitempty"`
	MergeOrder   int            `json:"merge_order"`
	ReleaseOrder int            `json:"release_order,omitempty"`
	StartedAt    *time.Time     `json:"started_at,omitempty"`
	CompletedAt  *time.Time     `json:"completed_at,omitempty"`
	Error        string         `json:"error,omitempty"`
	Scope        ScopePacket    `json:"scope"`
	Config       PipelineConfig `json:"config"`
}

type RepoImpact struct {
	Repo         string `json:"repo"`
	Role         string `json:"role"`
	ChangeType   string `json:"change_type,omitempty"`
	OwnerRole    string `json:"owner_role,omitempty"`
	DependsOn    string `json:"depends_on,omitempty"`
	ChildIssue   string `json:"child_issue,omitempty"`
	PR           string `json:"pr,omitempty"`
	ReleaseOrder string `json:"release_order,omitempty"`
	Verification string `json:"verification,omitempty"`
}

type GraphEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type AuditEvent struct {
	ID             string    `json:"id"`
	Time           time.Time `json:"time"`
	Source         string    `json:"source"`
	Action         string    `json:"action"`
	IntakeID       string    `json:"intake_id"`
	PipelineID     string    `json:"pipeline_id,omitempty"`
	PRNumber       int       `json:"pr_number,omitempty"`
	SourceRepo     string    `json:"source_repo"`
	SourceIssue    int       `json:"source_issue"`
	SlackTeam      string    `json:"slack_team,omitempty"`
	SlackChannel   string    `json:"slack_channel,omitempty"`
	SlackThreadTS  string    `json:"slack_thread_ts,omitempty"`
	SlackUser      string    `json:"slack_user,omitempty"`
	GitHubLogin    string    `json:"github_login,omitempty"`
	Role           string    `json:"role,omitempty"`
	ResultingState string    `json:"resulting_state"`
	Body           string    `json:"body,omitempty"`
}
