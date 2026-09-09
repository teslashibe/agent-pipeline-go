package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clearPolicyEnv blanks every AGENT_STACK_* var the policy reads so file/default
// assertions are hermetic regardless of the caller's shell.
func clearPolicyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"AGENT_STACK_MERGE_CHILD_PRS", "AGENT_STACK_MERGE_FINAL_PR",
		"AGENT_STACK_MAX_REVIEW_ITERATIONS", "AGENT_STACK_DEFERRED_ACS",
		"AGENT_STACK_ESCALATION_AFTER_BLOCKED_TICKS", "AGENT_STACK_ESCALATION_CHANNEL",
		"AGENT_STACK_ESCALATION_MENTION", "AGENT_STACK_OPERATOR_MODE",
		"AGENT_STACK_OPERATOR_AUTHORITY", "AGENT_STACK_OPERATOR_BUDGET",
		"AGENT_STACK_OPERATOR_PROVIDER", "AGENT_STACK_OPERATOR_MODEL",
		"AGENT_STACK_EFFORT", "AGENT_STACK_CLEANUP_ON_NODE_MERGE",
		"AGENT_STACK_CLEANUP_ON_STACK_COMPLETE", "AGENT_STACK_CLEANUP_INCLUDE_REMOTE",
		"AGENT_STACK_FINAL_PR_CLOSES_ISSUES",
		"AGENT_STACK_FINAL_REVIEW_PROVIDER", "AGENT_STACK_FINAL_REVIEW_MODEL",
		"AGENT_STACK_FINAL_REVIEW_TIMEOUT", "AGENT_STACK_FINAL_REVIEW_FAILOVER",
		"AGENT_STACK_PROVIDERS_FAILOVER", "AGENT_STACK_ON_SESSION_LIMIT",
		"AGENT_STACK_WORKER_START_TIMEOUT_SECONDS", "AGENT_STACK_WORKER_START_MAX_ATTEMPTS",
		"AGENT_STACK_REBASE_REFIX_MAX_ATTEMPTS",
		"AGENT_STACK_PROVIDER_ACCOUNTS", "AGENT_STACK_ACCOUNT_ROTATION",
		"AGENT_STACK_ADVERSARIAL_ENABLED", "AGENT_STACK_ADVERSARIAL_PROVIDER",
		"AGENT_STACK_ADVERSARIAL_MODEL", "AGENT_STACK_ADVERSARIAL_EFFORT",
		"AGENT_STACK_ADVERSARIAL_TIMEOUT_SECONDS", "AGENT_STACK_ADVERSARIAL_ON_FAIL",
		"AGENT_STACK_ADVERSARIAL_ON_PASS_WITH_RISKS", "AGENT_STACK_ADVERSARIAL_FOCUS",
		"AGENT_STACK_ADVERSARIAL_COMMANDS", "AGENT_STACK_ADVERSARIAL_INCLUDE_EPIC",
		"AGENT_STACK_ADVERSARIAL_REQUIRE_BEFORE_FINAL_PR", "AGENT_STACK_ADVERSARIAL_FIX_LOOP_ENABLED",
		"AGENT_STACK_ADVERSARIAL_FIX_SEVERITIES", "AGENT_STACK_ADVERSARIAL_FIX_MAX_ITERATIONS",
		"AGENT_STACK_ADVERSARIAL_FIX_ON_PROVIDER_TIMEOUT", "AGENT_STACK_ADVERSARIAL_FIX_REQUIRE_PASS",
	} {
		t.Setenv(k, "")
	}
}

func TestSupervisorPolicyAdversarialFinalFileAndEnv(t *testing.T) {
	clearPolicyEnv(t)
	path := filepath.Join(t.TempDir(), "policy.yaml")
	raw := `adversarial_final:
  enabled: true
  provider: codex
  model: terra
  effort: high
  timeout_seconds: 14400
  on_fail: follow_up
  on_pass_with_risks: human_gate
  focus: [correctness, edge cases]
  commands: [go test ./...]
  include_epic: true
  require_before_final_pr: true
  fix_loop:
    enabled: true
    severities: [high, medium, low]
    max_iterations: 0
    on_provider_timeout: resume
    require_pass_to_open_final_pr: true
`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if !p.AdversarialFinal.Enabled || p.AdversarialFinal.Model != "terra" || p.AdversarialFinal.FixLoop.MaxIterations != 2 {
		t.Fatalf("adversarial policy = %+v", p.AdversarialFinal)
	}
	if got := p.AdversarialFinal.FixLoop.Severities; len(got) != 4 {
		t.Fatalf("severities=%v", got)
	}
	t.Setenv("AGENT_STACK_ADVERSARIAL_MODEL", "stronger")
	t.Setenv("AGENT_STACK_ADVERSARIAL_COMMANDS", "go test ./...,go vet ./...")
	p, err = ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.AdversarialFinal.Model != "stronger" || len(p.AdversarialFinal.Commands) != 2 {
		t.Fatalf("env overlay=%+v", p.AdversarialFinal)
	}
}

func TestSupervisorPolicyAdversarialExplicitFalseIsPreserved(t *testing.T) {
	clearPolicyEnv(t)
	path := filepath.Join(t.TempDir(), "policy.yaml")
	raw := `adversarial_final:
  enabled: true
  include_epic: false
  require_before_final_pr: false
  fix_loop:
    enabled: false
    require_pass_to_open_final_pr: false
`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.AdversarialFinal.IncludeEpic || p.AdversarialFinal.RequireBeforeFinalPR || p.AdversarialFinal.FixLoop.Enabled || p.AdversarialFinal.FixLoop.RequirePassToOpenFinalPR {
		t.Fatalf("explicit false values were overwritten: %+v", p.AdversarialFinal)
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip SupervisorPolicy
	if err := json.Unmarshal(data, &roundTrip); err != nil {
		t.Fatal(err)
	}
	roundTrip.Normalize()
	if roundTrip.AdversarialFinal.RequireBeforeFinalPR || roundTrip.AdversarialFinal.FixLoop.Enabled {
		t.Fatalf("round-trip false values overwritten: %+v", roundTrip.AdversarialFinal)
	}
}

func TestSupervisorPolicyHostVerificationLoadsFromYAMLAndJSON(t *testing.T) {
	clearPolicyEnv(t)
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "yaml",
			raw: `host_verification:
  commands:
    - target: package/x
      command: go test ./...
      timeout_seconds: 120
  timeout_seconds: 900
  max_output_bytes: 4096
`,
		},
		{
			name: "json",
			raw:  `{"host_verification":{"commands":[{"target":"package/x","command":"go test ./...","timeout_seconds":120}],"timeout_seconds":900,"max_output_bytes":4096}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "policy")
			if err := os.WriteFile(path, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			p, err := ResolveSupervisorPolicy(path)
			if err != nil {
				t.Fatalf("ResolveSupervisorPolicy: %v", err)
			}
			config := p.HostVerification
			if config == nil || config.TimeoutSeconds != 900 || config.MaxOutputBytes != 4096 || len(config.Commands) != 1 {
				t.Fatalf("host verification config = %#v", config)
			}
			if config.Commands[0].Target != "package/x" || config.Commands[0].Command != "go test ./..." || config.Commands[0].TimeoutSeconds != 120 {
				t.Fatalf("host verification command = %#v", config.Commands[0])
			}
		})
	}
}

func TestSupervisorPolicyRejectsInvalidHostVerification(t *testing.T) {
	clearPolicyEnv(t)
	path := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(path, []byte("host_verification:\n  commands: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveSupervisorPolicy(path); err == nil || !strings.Contains(err.Error(), "host_verification") {
		t.Fatalf("ResolveSupervisorPolicy error = %v, want host verification validation error", err)
	}
}

func TestDefaultSupervisorPolicy(t *testing.T) {
	clearPolicyEnv(t)
	p := DefaultSupervisorPolicy()
	if p.Merge.ChildPRs != SupervisorMergeSupervisor {
		t.Errorf("merge.child_prs default = %q, want %q", p.Merge.ChildPRs, SupervisorMergeSupervisor)
	}
	if p.Merge.FinalPR != SupervisorMergeHuman {
		t.Errorf("merge.final_pr default = %q, want %q", p.Merge.FinalPR, SupervisorMergeHuman)
	}
	if p.Review.MaxIterations != 7 {
		t.Errorf("review.max_iterations default = %d, want 7", p.Review.MaxIterations)
	}
	if p.Review.DeferredACs != SupervisorDeferredACsBlock {
		t.Errorf("review.deferred_acs default = %q, want %q", p.Review.DeferredACs, SupervisorDeferredACsBlock)
	}
	if p.Operator.Mode != SupervisorOperatorModeAct {
		t.Errorf("operator.mode default = %q, want %q", p.Operator.Mode, SupervisorOperatorModeAct)
	}
	// AC 5 cleanup defaults.
	if p.Cleanup.OnNodeMerge != SupervisorCleanupDeleteRemoteBranch {
		t.Errorf("cleanup.on_node_merge default = %q, want %q", p.Cleanup.OnNodeMerge, SupervisorCleanupDeleteRemoteBranch)
	}
	if p.Cleanup.OnStackComplete != SupervisorCleanupPrune {
		t.Errorf("cleanup.on_stack_complete default = %q, want %q", p.Cleanup.OnStackComplete, SupervisorCleanupPrune)
	}
	if !p.Cleanup.FinalPRClosesIssues {
		t.Errorf("cleanup.final_pr_closes_issues default = false, want true")
	}
	if p.Cleanup.SweepFollowUps != SupervisorSweepFollowUpsVerifyAndClose {
		t.Errorf("cleanup.sweep_follow_ups default = %q, want %q", p.Cleanup.SweepFollowUps, SupervisorSweepFollowUpsVerifyAndClose)
	}
	if p.FinalReview.Provider != DefaultFinalReviewProvider {
		t.Errorf("final_review.provider default = %q, want %q", p.FinalReview.Provider, DefaultFinalReviewProvider)
	}
	if p.FinalReview.Model != DefaultAgentModel || p.FinalReview.Timeout != "" || len(p.FinalReview.Failover) != 0 {
		t.Errorf("final_review model/timeout/failover defaults wrong, got %+v", p.FinalReview)
	}
	if !p.AdversarialFinal.Enabled {
		t.Errorf("adversarial_final.enabled default = false, want true")
	}
	if p.AdversarialFinal.Provider != DefaultAdversarialProvider || p.AdversarialFinal.Effort != DefaultAdversarialEffort || p.AdversarialFinal.FixLoop.MaxIterations != 2 {
		t.Errorf("adversarial_final defaults = %+v", p.AdversarialFinal)
	}
	// providers.failover defaults empty; on_session_limit defaults to sleep (#200).
	if len(p.Providers.Failover) != 0 {
		t.Errorf("providers.failover should default empty, got %#v", p.Providers.Failover)
	}
	if p.Providers.OnSessionLimit != DefaultOnSessionLimit {
		t.Errorf("providers.on_session_limit default = %q, want %q", p.Providers.OnSessionLimit, DefaultOnSessionLimit)
	}
	// rebase_refix.max_attempts defaults to the bounded cap (#206).
	if p.RebaseRefix.MaxAttempts != DefaultRebaseRefixMaxAttempts {
		t.Errorf("rebase_refix.max_attempts default = %d, want %d", p.RebaseRefix.MaxAttempts, DefaultRebaseRefixMaxAttempts)
	}
}

func TestSupervisorPolicyRebaseRefixFileAndEnv(t *testing.T) {
	clearPolicyEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	if err := os.WriteFile(path, []byte("rebase_refix:\n  max_attempts: 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.RebaseRefix.MaxAttempts != 5 {
		t.Fatalf("rebase_refix.max_attempts from file = %d, want 5", p.RebaseRefix.MaxAttempts)
	}
	// Env overlay wins over the file.
	t.Setenv("AGENT_STACK_REBASE_REFIX_MAX_ATTEMPTS", "7")
	p, err = ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.RebaseRefix.MaxAttempts != 7 {
		t.Fatalf("rebase_refix.max_attempts from env = %d, want 7", p.RebaseRefix.MaxAttempts)
	}
}

// TestSupervisorPolicyWorkerStartTimeoutDefaultsAndEnv covers the #205 worker-start
// timeout class: Normalize applies the generous default and its retry cap, and the
// env overrides win over the default.
func TestSupervisorPolicyWorkerStartTimeoutDefaultsAndEnv(t *testing.T) {
	clearPolicyEnv(t)

	p := DefaultSupervisorPolicy()
	if p.Timeouts.WorkerStartSeconds != DefaultSupervisorWorkerStartSeconds {
		t.Errorf("timeouts.worker_start_seconds default = %d, want %d", p.Timeouts.WorkerStartSeconds, DefaultSupervisorWorkerStartSeconds)
	}
	if p.Timeouts.WorkerStartMaxAttempts != DefaultSupervisorWorkerStartMaxAttempts {
		t.Errorf("timeouts.worker_start_max_attempts default = %d, want %d", p.Timeouts.WorkerStartMaxAttempts, DefaultSupervisorWorkerStartMaxAttempts)
	}

	t.Setenv("AGENT_STACK_WORKER_START_TIMEOUT_SECONDS", "720")
	t.Setenv("AGENT_STACK_WORKER_START_MAX_ATTEMPTS", "6")
	resolved, err := ResolveSupervisorPolicy("")
	if err != nil {
		t.Fatalf("ResolveSupervisorPolicy: %v", err)
	}
	if resolved.Timeouts.WorkerStartSeconds != 720 {
		t.Errorf("env worker_start_seconds = %d, want 720", resolved.Timeouts.WorkerStartSeconds)
	}
	if resolved.Timeouts.WorkerStartMaxAttempts != 6 {
		t.Errorf("env worker_start_max_attempts = %d, want 6", resolved.Timeouts.WorkerStartMaxAttempts)
	}
}

func TestSupervisorPolicyProvidersFailoverFileAndEnv(t *testing.T) {
	clearPolicyEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	yaml := `
providers:
  failover: [claude, codex, gemini]
  on_session_limit: failover
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Providers.Failover) != 3 || p.Providers.Failover[0] != "claude" || p.Providers.Failover[2] != "gemini" {
		t.Fatalf("providers.failover from file = %#v, want [claude codex gemini]", p.Providers.Failover)
	}
	if p.Providers.OnSessionLimit != SupervisorOnSessionLimitFailover {
		t.Fatalf("providers.on_session_limit from file = %q, want failover", p.Providers.OnSessionLimit)
	}

	// Env overlay wins over the file.
	t.Setenv("AGENT_STACK_PROVIDERS_FAILOVER", "codex, gemini")
	t.Setenv("AGENT_STACK_ON_SESSION_LIMIT", "sleep")
	p, err = ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Providers.Failover) != 2 || p.Providers.Failover[0] != "codex" || p.Providers.Failover[1] != "gemini" {
		t.Fatalf("env providers.failover = %#v, want [codex gemini]", p.Providers.Failover)
	}
	if p.Providers.OnSessionLimit != SupervisorOnSessionLimitSleep {
		t.Fatalf("env on_session_limit = %q, want sleep", p.Providers.OnSessionLimit)
	}
}

// TestSupervisorPolicyProviderAccountsFileAndEnv covers AC 5: the account pool
// config parses/defaults from a policy file and env overrides win.
func TestSupervisorPolicyProviderAccountsFileAndEnv(t *testing.T) {
	clearPolicyEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	yaml := `
providers:
  accounts:
    claude: [claude-a, claude-b, claude-b]
    codex: [codex-a]
    gemini: []
  account_rotation: least_recently_limited
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Providers.Accounts["claude"]; len(got) != 2 || got[0] != "claude-a" || got[1] != "claude-b" {
		t.Fatalf("claude accounts = %#v, want deduped [claude-a claude-b]", got)
	}
	if _, ok := p.Providers.Accounts["gemini"]; ok {
		t.Fatalf("empty gemini pool should be dropped, got %#v", p.Providers.Accounts)
	}
	if p.Providers.AccountRotation != AccountRotationLRU {
		t.Fatalf("account_rotation = %q, want least_recently_limited", p.Providers.AccountRotation)
	}

	// Env overlay wins over the file.
	t.Setenv("AGENT_STACK_PROVIDER_ACCOUNTS", "claude=x,y;codex=z")
	t.Setenv("AGENT_STACK_ACCOUNT_ROTATION", "round_robin")
	p, err = ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Providers.Accounts["claude"]; len(got) != 2 || got[0] != "x" || got[1] != "y" {
		t.Fatalf("env claude accounts = %#v, want [x y]", got)
	}
	if got := p.Providers.Accounts["codex"]; len(got) != 1 || got[0] != "z" {
		t.Fatalf("env codex accounts = %#v, want [z]", got)
	}
	if p.Providers.AccountRotation != AccountRotationRoundRobin {
		t.Fatalf("env account_rotation = %q, want round_robin", p.Providers.AccountRotation)
	}
}

func TestSupervisorPolicyFinalReviewFileAndEnv(t *testing.T) {
	clearPolicyEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	yaml := `
final_review:
  provider: codex
  model: gpt-5-codex
  timeout: 20m
  failover: [claude, gemini]
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.FinalReview.Provider != "codex" || p.FinalReview.Model != "gpt-5-codex" || p.FinalReview.Timeout != "20m" {
		t.Fatalf("final_review from file = %+v", p.FinalReview)
	}
	if len(p.FinalReview.Failover) != 2 || p.FinalReview.Failover[0] != "claude" || p.FinalReview.Failover[1] != "gemini" {
		t.Fatalf("final_review.failover = %#v, want [claude gemini]", p.FinalReview.Failover)
	}
	// Env overlay wins over the file.
	t.Setenv("AGENT_STACK_FINAL_REVIEW_PROVIDER", "claude")
	t.Setenv("AGENT_STACK_FINAL_REVIEW_MODEL", "opus")
	t.Setenv("AGENT_STACK_FINAL_REVIEW_TIMEOUT", "5m")
	t.Setenv("AGENT_STACK_FINAL_REVIEW_FAILOVER", "codex, gemini")
	p, err = ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.FinalReview.Provider != "claude" || p.FinalReview.Model != "opus" || p.FinalReview.Timeout != "5m" {
		t.Fatalf("env should win, got %+v", p.FinalReview)
	}
	if len(p.FinalReview.Failover) != 2 || p.FinalReview.Failover[0] != "codex" || p.FinalReview.Failover[1] != "gemini" {
		t.Fatalf("env failover = %#v, want [codex gemini]", p.FinalReview.Failover)
	}
}

func TestLoadSupervisorPolicyFile(t *testing.T) {
	clearPolicyEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	yaml := `
merge:
  child_prs: supervisor
review:
  max_iterations: 9
  deferred_acs: allow
escalation:
  after_blocked_ticks: 7
  channel: "#ops"
operator:
  mode: daemon
  authority: [merge, comment]
cleanup:
  on_node_merge: none
  final_pr_closes_issues: false
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ResolveSupervisorPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.Merge.ChildPRs != SupervisorMergeSupervisor {
		t.Errorf("merge.child_prs = %q, want supervisor", p.Merge.ChildPRs)
	}
	if p.Review.MaxIterations != 9 {
		t.Errorf("review.max_iterations = %d, want 9", p.Review.MaxIterations)
	}
	if p.Review.DeferredACs != SupervisorDeferredACsAllow {
		t.Errorf("review.deferred_acs = %q, want allow", p.Review.DeferredACs)
	}
	if p.Escalation.AfterBlockedTicks != 7 || p.Escalation.Channel != "#ops" {
		t.Errorf("escalation = %+v, want ticks=7 channel=#ops", p.Escalation)
	}
	if p.Operator.Mode != "daemon" || len(p.Operator.Authority) != 2 {
		t.Errorf("operator = %+v", p.Operator)
	}
	if p.Cleanup.OnNodeMerge != SupervisorCleanupNone {
		t.Errorf("cleanup.on_node_merge = %q, want none", p.Cleanup.OnNodeMerge)
	}
	// Explicit false must survive Normalize (not clobbered to default true).
	if p.Cleanup.FinalPRClosesIssues {
		t.Errorf("cleanup.final_pr_closes_issues = true, want explicit false preserved")
	}
	// Unset cleanup fields still default.
	if p.Cleanup.OnStackComplete != SupervisorCleanupPrune {
		t.Errorf("cleanup.on_stack_complete = %q, want prune", p.Cleanup.OnStackComplete)
	}
}

// AC 3: env overrides win over file values.
func TestResolveSupervisorPolicyEnvPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	yaml := `
merge:
  child_prs: human
review:
  max_iterations: 3
  deferred_acs: block
operator:
  effort: low
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		env   map[string]string
		check func(SupervisorPolicy) (got, want string)
	}{
		{
			name: "child_prs env wins",
			env:  map[string]string{"AGENT_STACK_MERGE_CHILD_PRS": "supervisor"},
			check: func(p SupervisorPolicy) (string, string) {
				return p.Merge.ChildPRs, SupervisorMergeSupervisor
			},
		},
		{
			name: "max_iterations env wins",
			env:  map[string]string{"AGENT_STACK_MAX_REVIEW_ITERATIONS": "11"},
			check: func(p SupervisorPolicy) (string, string) {
				return itoa(p.Review.MaxIterations), "11"
			},
		},
		{
			name: "deferred_acs env wins",
			env:  map[string]string{"AGENT_STACK_DEFERRED_ACS": "allow"},
			check: func(p SupervisorPolicy) (string, string) {
				return p.Review.DeferredACs, SupervisorDeferredACsAllow
			},
		},
		{
			name: "effort env wins",
			env:  map[string]string{"AGENT_STACK_EFFORT": "high"},
			check: func(p SupervisorPolicy) (string, string) {
				return p.Operator.Effort, "high"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearPolicyEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			p, err := ResolveSupervisorPolicy(path)
			if err != nil {
				t.Fatal(err)
			}
			got, want := tc.check(p)
			if got != want {
				t.Errorf("env override lost: got %q, want %q", got, want)
			}
		})
	}
}

// AC 5: cleanup fields round-trip through stack-state JSON.
func TestSupervisorPolicyCleanupRoundTrip(t *testing.T) {
	sup := IssueStackSupervisorPolicy{}
	sup.Policy = DefaultSupervisorPolicy()
	// Operator sets explicit false before persist.
	sup.Policy.Cleanup.FinalPRClosesIssues = false

	raw, err := json.Marshal(sup)
	if err != nil {
		t.Fatal(err)
	}
	var back IssueStackSupervisorPolicy
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	back.Policy.Normalize()
	if back.Policy.Cleanup.OnNodeMerge != SupervisorCleanupDeleteRemoteBranch {
		t.Errorf("round-trip on_node_merge = %q", back.Policy.Cleanup.OnNodeMerge)
	}
	if back.Policy.Cleanup.OnStackComplete != SupervisorCleanupPrune {
		t.Errorf("round-trip on_stack_complete = %q", back.Policy.Cleanup.OnStackComplete)
	}
	// Explicit false must survive the round-trip and re-normalization.
	if back.Policy.Cleanup.FinalPRClosesIssues {
		t.Errorf("round-trip final_pr_closes_issues = true, want persisted false")
	}
}

// AC 2: old stack JSON with allow_supervisor_auto_approval=true behaves
// identically to merge.child_prs=supervisor.
func TestSupervisorPolicyLegacyMigration(t *testing.T) {
	legacy := []byte(`{"supervisor":{"allow_supervisor_auto_approval":true},"stack_id":"s","repo":"o/r","base_branch":"main","feature_branch":"feature/x","status":"pending","nodes":[]}`)
	var stack IssueStack
	if err := json.Unmarshal(legacy, &stack); err != nil {
		t.Fatal(err)
	}
	stack.NormalizeSupervisorPolicy()
	if stack.Supervisor.Policy.Merge.ChildPRs != SupervisorMergeSupervisor {
		t.Errorf("legacy migration merge.child_prs = %q, want supervisor", stack.Supervisor.Policy.Merge.ChildPRs)
	}
	if !stack.Supervisor.Policy.SupervisorAutoApproves() {
		t.Errorf("SupervisorAutoApproves() = false, want true after migration")
	}
	if !stack.Supervisor.AllowSupervisorAutoApproval {
		t.Errorf("legacy AllowSupervisorAutoApproval flag dropped after normalize")
	}

	// A fresh policy with merge.child_prs=supervisor must behave identically.
	var modern IssueStack
	modern.Supervisor.Policy.Merge.ChildPRs = SupervisorMergeSupervisor
	modern.NormalizeSupervisorPolicy()
	if modern.Supervisor.AllowSupervisorAutoApproval != stack.Supervisor.AllowSupervisorAutoApproval {
		t.Errorf("modern vs legacy auto-approval mismatch")
	}
	// Unattended stacks default to provider failover when on_session_limit was
	// unset before Normalize (#228).
	if modern.Supervisor.Policy.Providers.OnSessionLimit != SupervisorOnSessionLimitFailover {
		t.Errorf("stack default on_session_limit = %q, want failover", modern.Supervisor.Policy.Providers.OnSessionLimit)
	}
	if len(modern.Supervisor.Policy.Providers.Failover) == 0 {
		t.Errorf("stack default providers.failover should be non-empty")
	}

	// Explicit sleep must survive NormalizeSupervisorPolicy.
	var explicitSleep IssueStack
	explicitSleep.Supervisor.Policy.Providers.OnSessionLimit = SupervisorOnSessionLimitSleep
	explicitSleep.NormalizeSupervisorPolicy()
	if explicitSleep.Supervisor.Policy.Providers.OnSessionLimit != SupervisorOnSessionLimitSleep {
		t.Errorf("explicit sleep overwritten to %q", explicitSleep.Supervisor.Policy.Providers.OnSessionLimit)
	}
}

func TestSupervisorPolicySweepFollowUpsOverrideAndCoercion(t *testing.T) {
	cases := map[string]string{
		"verify_and_close": SupervisorSweepFollowUpsVerifyAndClose,
		"dedupe_only":      SupervisorSweepFollowUpsDedupeOnly,
		"off":              SupervisorSweepFollowUpsOff,
		"DEDUPE_ONLY":      SupervisorSweepFollowUpsDedupeOnly,     // case-insensitive
		"garbage":          SupervisorSweepFollowUpsVerifyAndClose, // unknown coerces to default
		"":                 SupervisorSweepFollowUpsVerifyAndClose, // empty defaults
	}
	for in, want := range cases {
		p := SupervisorPolicy{Cleanup: SupervisorCleanupPolicy{SweepFollowUps: in}}
		p.Normalize()
		if p.Cleanup.SweepFollowUps != want {
			t.Errorf("sweep_follow_ups %q -> %q, want %q", in, p.Cleanup.SweepFollowUps, want)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}
