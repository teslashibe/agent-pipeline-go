// Code generated for test support: aliases to core pipeline symbols. DO NOT EDIT MANUALLY beyond regeneration.
package slack

import pipeline "github.com/teslashibe/agent-pipeline-go"

type (
	BeforeAfterRow            = pipeline.BeforeAfterRow
	DashboardIssue            = pipeline.DashboardIssue
	DiskStore                 = pipeline.DiskStore
	GraphEdge                 = pipeline.GraphEdge
	HandoffGitHubClient       = pipeline.HandoffGitHubClient
	HandoffInput              = pipeline.HandoffInput
	HandoffService            = pipeline.HandoffService
	IntakeCommandResult       = pipeline.IntakeCommandResult
	IntakeEnrichment          = pipeline.IntakeEnrichment
	IntakeRequest             = pipeline.IntakeRequest
	IntakeRoutingHints        = pipeline.IntakeRoutingHints
	IntakeService             = pipeline.IntakeService
	IntakeSource              = pipeline.IntakeSource
	IntakeState               = pipeline.IntakeState
	Issue                     = pipeline.Issue
	IssueDiscoveryService     = pipeline.IssueDiscoveryService
	PipelineCheckSummary      = pipeline.PipelineCheckSummary
	PipelineCommand           = pipeline.PipelineCommand
	PipelineConfig            = pipeline.PipelineConfig
	PipelineStarterFunc       = pipeline.PipelineStarterFunc
	PipelineState             = pipeline.PipelineState
	RepoImpact                = pipeline.RepoImpact
	ScopedTicketDraft         = pipeline.ScopedTicketDraft
	ScopedTicketGitHubClient  = pipeline.ScopedTicketGitHubClient
	ScopedTicketRisk          = pipeline.ScopedTicketRisk
	ScopedTicketService       = pipeline.ScopedTicketService
	SlackActor                = pipeline.SlackActor
	SlackIntakeAdapter        = pipeline.SlackIntakeAdapter
	SlackIntakeClient         = pipeline.SlackIntakeClient
	SlackPipelineAdapter      = pipeline.SlackPipelineAdapter
	SlackPresentationConfig   = pipeline.SlackPresentationConfig
	SlackPresentationIdentity = pipeline.SlackPresentationIdentity
	SlackThreadRef            = pipeline.SlackThreadRef
	SlackUserMapping          = pipeline.SlackUserMapping
	StageResult               = pipeline.StageResult
	TicketRef                 = pipeline.TicketRef
	Workspace                 = pipeline.Workspace
	WorkspacePipelineDefaults = pipeline.WorkspacePipelineDefaults
	WorkspaceRegistry         = pipeline.WorkspaceRegistry
	WorkspaceTicketRouting    = pipeline.WorkspaceTicketRouting
	ReviewVerdict             = pipeline.ReviewVerdict
	IssueListOptions          = pipeline.IssueListOptions
	ScopeGraphInput           = pipeline.ScopeGraphInput
)

var (
	DefaultIntakeReadyLabel         = pipeline.DefaultIntakeReadyLabel
	IntakeCommandApproveScope       = pipeline.IntakeCommandApproveScope
	IntakeRequestEvent              = pipeline.IntakeRequestEvent
	IntakeRoleMaintainer            = pipeline.IntakeRoleMaintainer
	IntakeRolePipelineRunner        = pipeline.IntakeRolePipelineRunner
	IntakeRoleScopingAgent          = pipeline.IntakeRoleScopingAgent
	IntakeSchemaVersion             = pipeline.IntakeSchemaVersion
	IntakeStatusApprovedForDev      = pipeline.IntakeStatusApprovedForDev
	IntakeStatusHandedOff           = pipeline.IntakeStatusHandedOff
	IntakeStatusScopedTicket        = pipeline.IntakeStatusScopedTicket
	IntakeStatusScoping             = pipeline.IntakeStatusScoping
	NewGH                           = pipeline.NewGH
	NewIntakeDiskStoreAt            = pipeline.NewIntakeDiskStoreAt
	NewPipelineStore                = pipeline.NewPipelineStore
	NewSlackIdentityMapper          = pipeline.NewSlackIdentityMapper
	OrchestrationNodePending        = pipeline.OrchestrationNodePending
	OrchestrationNodeRunning        = pipeline.OrchestrationNodeRunning
	ParseSlackInteraction           = pipeline.ParseSlackInteraction
	PipelineApprovalApproved        = pipeline.PipelineApprovalApproved
	PipelineCommandApprove          = pipeline.PipelineCommandApprove
	PipelineCommandRecover          = pipeline.PipelineCommandRecover
	PipelineCommandRequestChanges   = pipeline.PipelineCommandRequestChanges
	PipelineFailureProviderOutput   = pipeline.PipelineFailureProviderOutput
	PipelineStatusCompleted         = pipeline.PipelineStatusCompleted
	PipelineStatusFailed            = pipeline.PipelineStatusFailed
	PipelineStatusManualReview      = pipeline.PipelineStatusManualReview
	PipelineStatusPaused            = pipeline.PipelineStatusPaused
	PipelineStatusRecovered         = pipeline.PipelineStatusRecovered
	PipelineStatusRunning           = pipeline.PipelineStatusRunning
	ProviderCodex                   = pipeline.ProviderCodex
	ReadyForDevLabel                = pipeline.ReadyForDevLabel
	RunPipeline                     = pipeline.RunPipeline
	ScopedTicketLabel               = pipeline.ScopedTicketLabel
	WorkspaceTicketModeUpdateSource = pipeline.WorkspaceTicketModeUpdateSource
	NewDiskStoreAt                  = pipeline.NewDiskStoreAt
	BuildScopeGraph                 = pipeline.BuildScopeGraph
)
