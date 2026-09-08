package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	codegen "github.com/teslashibe/codegen-go"
)

// operator.go holds the agent-operator provider seam and the structured
// decision contract used by the issue-stack supervisor's policy-bounded
// recovery step (issue #156). The operator diagnoses a blocked node and returns
// a decision; the supervisor — never the operator — validates and executes it.
// See docs/specs/supervisor-policy.md and docs/specs/issue-stack.md.

// Operator action identifiers. Each maps to exactly one supervisor service
// method. The hard exclusions below are intentionally absent from this list and
// are rejected in code regardless of policy authority.
const (
	OperatorActionRecoverManualMerge  = "recover_manual_merge"
	OperatorActionAcceptChildResidual = "accept_child_residual"
	OperatorActionResumeWorker        = "resume_worker"
	OperatorActionRefreshStaleBranch  = "refresh_stale_branch"
	OperatorActionRefreshChildPR      = "refresh_child_pr"
	OperatorActionRebaseAndRefix      = "rebase_and_refix"
	OperatorActionFileFollowUpIssue   = "file_follow_up_issue"

	// OperatorActionEscalate and OperatorActionNoAction are operator declines:
	// the operator judged the case beyond its runbook and hands it back to the
	// supervisor's escalation path (issue #155).
	OperatorActionEscalate = "escalate"
	OperatorActionNoAction = "no_action"
)

// DefaultOperatorAuthority is the initial authority list a run grants the
// operator when policy.operator.authority is unset.
var DefaultOperatorAuthority = []string{
	OperatorActionRecoverManualMerge,
	OperatorActionAcceptChildResidual,
	OperatorActionResumeWorker,
	OperatorActionRefreshStaleBranch,
	OperatorActionRefreshChildPR,
	OperatorActionRebaseAndRefix,
	OperatorActionFileFollowUpIssue,
}

// OperatorHardExclusions can never be granted to the operator, whatever policy
// says. Enforced in code (ValidateOperatorAuthority), not in the prompt.
var OperatorHardExclusions = []string{
	"merge_final_pr",
	"modify_policy",
	"push_to_main",
	"edit_pipeline_source",
}

// OperatorDecision is the JSON contract the agent operator returns.
type OperatorDecision struct {
	Action        string   `json:"action"`
	Target        string   `json:"target,omitempty"`
	Justification string   `json:"justification,omitempty"`
	FollowUps     []string `json:"follow_ups,omitempty"`
}

// StackOperatorRequest is the fully-resolved invocation for one operator call.
type StackOperatorRequest struct {
	NoFailover bool
	Provider   Provider
	Model      string
	Effort     string
	WorkDir    string
	Prompt     string
	Timeout    time.Duration
}

// RunStackOperatorFunc is the overridable operator provider seam, mirroring
// RunProviderStageFunc so tests can swap in a fake operator (AC6). It builds a
// read-only agent — the operator inspects evidence and returns a decision; it
// never mutates repository or stack state.
var RunStackOperatorFunc = runStackOperator

func runStackOperator(ctx context.Context, req StackOperatorRequest) (*StageResult, error) {
	agent, opts, err := BuildAgent(req.Provider, req.Model, ModeReadOnly)
	if err != nil {
		return nil, err
	}
	if req.Timeout > 0 {
		opts = append(opts, codegen.WithTimeout(req.Timeout))
	}
	cfg := PipelineConfig{Provider: req.Provider, Effort: req.Effort}
	opts, err = providerInvocationOptions(cfg, "operator", opts)
	if err != nil {
		return nil, err
	}
	req.Prompt, err = appendScopeContract(req.Prompt, cfg)
	if err != nil {
		return nil, err
	}

	return runAgentStageOnce(ctx, cfg, agent, "operator", req.WorkDir, req.Prompt, opts...)
}

// ParseOperatorDecision extracts an OperatorDecision from a StageResult,
// mirroring extractReviewVerdict: it prefers the structured output, then falls
// back through the tolerant JSON-object extraction the review path uses.
func ParseOperatorDecision(res *StageResult) (*OperatorDecision, error) {
	if res == nil {
		return nil, fmt.Errorf("parse operator decision: nil result")
	}
	if len(res.StructuredOutput) > 0 {
		if d, err := decodeOperatorDecision(res.StructuredOutput); err == nil {
			return d, nil
		}
	}
	raw := strings.TrimSpace(res.Result)
	if raw == "" {
		raw = strings.TrimSpace(res.Output)
	}
	if raw == "" {
		return nil, fmt.Errorf("parse operator decision: empty operator output")
	}
	if d, err := decodeOperatorDecision([]byte(raw)); err == nil {
		return d, nil
	}
	for _, candidate := range extractJSONObjects(raw) {
		if d, err := decodeOperatorDecision([]byte(candidate)); err == nil {
			return d, nil
		}
	}
	return nil, fmt.Errorf("parse operator decision: no valid decision object in output (length %d)", len(raw))
}

func decodeOperatorDecision(raw []byte) (*OperatorDecision, error) {
	var d OperatorDecision
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	if strings.TrimSpace(d.Action) == "" {
		return nil, fmt.Errorf("operator decision has no action")
	}
	d.Action = strings.ToLower(strings.TrimSpace(d.Action))
	d.Target = strings.TrimSpace(d.Target)
	d.Justification = strings.TrimSpace(d.Justification)
	return &d, nil
}

// BuildStrictOperatorRetryPrompt re-prompts the operator for a clean decision
// object after a parse failure, mirroring buildStrictReviewRetryPrompt.
func BuildStrictOperatorRetryPrompt(raw string, parseErr error) string {
	prefix := raw
	if len(prefix) > 400 {
		prefix = prefix[:400]
	}
	return fmt.Sprintf(`STOP. Output exactly one top-level JSON object. No markdown, no code fences, no prose.

Your previous response could not be parsed (%v). It started with:
%s

Reply with ONLY the JSON object with these fields:
- action: one of %s (or "escalate"/"no_action" to hand back to a human).
- target: the finding id or node id the action applies to (may be empty).
- justification: one sentence explaining the decision.
- follow_ups: a list of follow-up issue titles (use [] for none).`,
		parseErr, prefix, strings.Join(DefaultOperatorAuthority, ", "))
}

// ValidateOperatorAuthority reports an error when action is a hard exclusion or
// is not present in the granted authority list. Hard exclusions are rejected
// even if (mistakenly) present in authority.
func ValidateOperatorAuthority(action string, authority []string) error {
	action = strings.ToLower(strings.TrimSpace(action))
	if action == "" {
		return fmt.Errorf("operator decision has no action")
	}
	for _, excluded := range OperatorHardExclusions {
		if action == excluded {
			return fmt.Errorf("operator action %q is a hard exclusion", action)
		}
	}
	granted := authority
	if len(granted) == 0 {
		granted = DefaultOperatorAuthority
	}
	for _, allowed := range granted {
		if action == strings.ToLower(strings.TrimSpace(allowed)) {
			return nil
		}
	}
	return fmt.Errorf("operator action %q is outside authority", action)
}
