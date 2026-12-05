package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	codegen "github.com/teslashibe/codegen-go"
)

type Provider string

const (
	ProviderClaude   Provider = "claude"
	ProviderCodex    Provider = "codex"
	ProviderGemini   Provider = "gemini"
	ProviderOpenCode Provider = "opencode"
)

type StageMode int

const (
	ModeReadOnly StageMode = iota
	ModeWrite
)

type StageResult struct {
	Result           string
	StructuredOutput json.RawMessage
	ExitCode         int
	Output           string
	ReviewOutput     *ReviewOutputDiagnostics
	// HostVerification is generated immediately before a read-only review when
	// PipelineConfig.HostVerification is enabled. It is carried with the stage
	// result so callers can retain the source-bound evidence alongside review
	// diagnostics without allowing a caller to inject it.
	HostVerification *HostVerificationReport
	// Account is the credential-pool account name (never a token) that served
	// this stage, stamped when a per-provider account pool is configured (#203).
	Account string
}

var ErrRateLimited = errors.New("agent: rate limited")

// ErrSessionLimited marks a longer-lived session / usage / weekly quota limit
// (distinct from the short-lived ErrRateLimited). The CLIs emit wording like
// "usage limit resets available …"; such a limit warrants a reset-aware wait or
// a failover to another provider rather than the short rate-limit backoff (#200).
var ErrSessionLimited = errors.New("agent: session/usage limit")

// ErrProviderAuthExhausted marks an opaque non-zero provider exit that a live
// auth probe has attributed to the provider CLI being logged out or out of
// quota. Unlike ErrRateLimited/ErrSessionLimited it is terminal: retrying will
// not self-heal, and an operator must re-authenticate (or the stage must fail
// over) before the node can make progress. Classifying it distinctly keeps the
// retry budget from being silently burned on a non-recoverable condition and
// lets the pipeline surface an actionable re-auth escalation (#212).
var ErrProviderAuthExhausted = errors.New("agent: provider auth/quota exhausted")

var ErrReviewVerdictInvalid = errors.New("agent: invalid review verdict")

// providerAuthProbeTimeout bounds the auth-status subprocess so an opaque
// exit-1 classification never blocks a stage for long. The probe runs at most
// once per failing attempt and only when the failure is otherwise unclassified.
const providerAuthProbeTimeout = 20 * time.Second

// probeProviderAuth is the overridable auth-probe seam. It defaults to the real
// ProviderAuthStatus subprocess check; tests inject a fake to drive
// classifyProviderExit deterministically without spawning a CLI.
var probeProviderAuth = ProviderAuthStatus

// namedCLI preserves the provider name in diagnostics when using fixed CLI arguments.
type namedCLI struct {
	codegen.Agent
	name string
}

func (a namedCLI) Name() string { return a.name }

func BuildAgent(p Provider, model string, mode StageMode) (codegen.Agent, []codegen.RunOption, error) {
	provider := normalizeProvider(p)
	cfg := codegen.Config{Model: model}
	opts := providerCredentialOptions()
	if model != "" {
		opts = append(opts, codegen.WithModel(model))
	}

	switch provider {
	case ProviderClaude:
		cfg.Type = "claude-code"
		if mode == ModeReadOnly {
			// The pinned Claude adapter skips permission prompts. Use the shared
			// CLI runner with a restricted tool set for read-only stages instead.
			args := []string{"-p", "--output-format", "text", "--tools", "Read,Grep,Glob", "--allowedTools", "Read,Grep,Glob", "--strict-mcp-config", "--disable-slash-commands", "--setting-sources", "", "--settings", `{"disableAllHooks":true}`}
			if model != "" {
				args = append(args, "--model", model)
			}
			return namedCLI{codegen.NewGenericCLI(codegen.Config{Command: "claude", Args: args}), "claude-code"}, opts, nil
		}
	case ProviderCodex:
		cfg.Type = "codex"
		sandbox := "workspace-write"
		if mode == ModeReadOnly {
			sandbox = "read-only"
		}
		cfg.Sandbox = sandbox
		opts = append(opts, codegen.WithSandbox(sandbox))
	case ProviderGemini:
		cfg.Type = "gemini"
		approval := "yolo"
		if mode == ModeReadOnly {
			approval = "plan"
		}
		cfg.ApprovalMode = approval
		opts = append(opts, codegen.WithApprovalMode(approval))
	case ProviderOpenCode:
		cfg.Type = "opencode"
		skip := mode == ModeWrite
		cfg.SkipPermissions = &skip
		opts = append(opts, codegen.WithSkipPermissions(skip))
	default:
		return nil, nil, fmt.Errorf("unknown provider %q", p)
	}

	agent, err := codegen.NewAgent(cfg)
	if err != nil {
		return nil, nil, err
	}
	return agent, opts, nil
}

func normalizeProvider(p Provider) Provider {
	switch strings.ToLower(strings.TrimSpace(string(p))) {
	case "", "claude", "claude-code":
		return ProviderClaude
	case "codex":
		return ProviderCodex
	case "gemini":
		return ProviderGemini
	case "opencode", "open-code":
		return ProviderOpenCode
	default:
		return p
	}
}

func modeForStage(stage string) StageMode {
	switch stage {
	case "plan", "review":
		return ModeReadOnly
	default:
		return ModeWrite
	}
}

func runProviderStage(ctx context.Context, cfg PipelineConfig, stage, workDir, prompt string) (*StageResult, error) {
	agent, opts, err := BuildAgent(cfg.Provider, modelForStage(cfg, stage), modeForStage(stage))
	if err != nil {
		return nil, err
	}
	opts = append(opts, codegen.WithTimeout(cfg.StageTimeout))

	opts, err = providerInvocationOptions(cfg, stage, opts)
	if err != nil {
		return nil, err
	}
	prompt, err = appendScopeContract(prompt, cfg)
	if err != nil {
		return nil, err
	}

	var res *StageResult
	if stage == "review" {
		res, err = runReviewStage(ctx, cfg, agent, prompt, workDir, opts...)
	} else {
		res, err = runAgentStageOnce(ctx, cfg, agent, stage, workDir, prompt, opts...)
	}
	if res != nil && strings.TrimSpace(cfg.Account) != "" {
		res.Account = cfg.Account
	}
	return res, err
}

var RunProviderStageFunc = runProviderStage

func runReviewStage(ctx context.Context, cfg PipelineConfig, agent codegen.Agent, prompt, workDir string, opts ...codegen.RunOption) (*StageResult, error) {
	var verification *HostVerificationReport
	if cfg.HostVerification != nil {
		var verificationErr error
		sourceRef := firstNonEmptyIntake(cfg.HostVerificationSourceRef, "HEAD")
		verification, verificationErr = RunHostVerificationFunc(ctx, HostVerificationRequest{
			RepoDir:        workDir,
			SourceRef:      sourceRef,
			ExpectedCommit: strings.TrimSpace(cfg.HostVerificationExpectedCommit),
			Config:         cloneHostVerificationConfig(*cfg.HostVerification),
		})
		if verificationErr != nil {
			return &StageResult{HostVerification: verification}, newHostVerificationError(verification, verificationErr.Error())
		}
		if verification == nil || !verification.Valid {
			reason := "host verification returned no valid evidence"
			if verification != nil {
				reason = firstNonEmptyIntake(verification.InvalidatedReason, verification.FailureReason, reason)
			}
			return &StageResult{HostVerification: verification}, newHostVerificationError(verification, reason)
		}
		prompt = appendHostVerificationEvidence(prompt, verification)
	}
	first, err := runAgentStageOnce(ctx, cfg, agent, "review", workDir, prompt, opts...)
	if first != nil && verification != nil {
		first.HostVerification = verification
	}
	if err != nil {
		return first, err
	}
	if verification != nil {
		if freshnessErr := CheckHostVerificationFreshness(ctx, verification); freshnessErr != nil {
			invalidateHostVerification(verification, freshnessErr.Error())
			return first, newHostVerificationError(verification, freshnessErr.Error())
		}
	}

	if verdict, recovery, perr := extractReviewVerdictResult(first); perr == nil {
		return reviewStageSuccess(first, verdict, recovery), nil
	} else {
		strictPrompt := buildStrictReviewRetryPrompt(first.Output, perr)
		if verification != nil {
			strictPrompt = appendHostVerificationEvidence(strictPrompt, verification)
		}
		second, err := runAgentStageOnce(ctx, cfg, agent, "review", workDir, strictPrompt, opts...)
		if second != nil && verification != nil {
			second.HostVerification = verification
		}
		if err != nil {
			return second, err
		}
		if verification != nil {
			if freshnessErr := CheckHostVerificationFreshness(ctx, verification); freshnessErr != nil {
				invalidateHostVerification(verification, freshnessErr.Error())
				return second, newHostVerificationError(verification, freshnessErr.Error())
			}
		}
		if verdict, retryRecovery, retryErr := extractReviewVerdictResult(second); retryErr == nil {
			return reviewStageSuccess(second, verdict, retryRecovery), nil
		} else {
			raw, rawTruncated := combineReviewRawOutputs(first.Output, second.Output)
			second.ReviewOutput = reviewOutputDiagnostics(first.Output, perr, recovery, second.Output, retryErr, retryRecovery, raw, rawTruncated)
			second.Output = raw
			second.Result = strings.TrimSpace(raw)
			return second, fmt.Errorf("%w: could not parse ReviewVerdict JSON object after strict retry: first attempt: %v; strict retry: %v; raw output length %d", ErrReviewVerdictInvalid, perr, retryErr, len(raw))
		}
	}
}

func cloneHostVerificationConfig(config HostVerificationConfig) HostVerificationConfig {
	clone := config
	clone.Commands = append([]HostVerificationCommand(nil), config.Commands...)
	return clone
}

func appendHostVerificationEvidence(prompt string, report *HostVerificationReport) string {
	if report == nil {
		return prompt
	}
	var b strings.Builder
	b.WriteString(prompt)
	b.WriteString("\n\nHOST-OWNED VERIFICATION EVIDENCE (already executed on the exact checkout):\n")
	b.WriteString("The host ran the explicit project commands below. Do not execute compiler, test, migration, or network commands yourself; inspect source read-only and use these results as the execution evidence. Raw logs remain private on the host.\n")
	b.WriteString(formatHostVerificationEvidence(report))
	return b.String()
}

func reviewStageSuccess(res *StageResult, verdict *ReviewVerdict, recovery *ReviewRecovery) *StageResult {
	if res == nil {
		res = &StageResult{}
	}
	b, _ := json.Marshal(verdict)
	res.StructuredOutput = b
	res.Result = string(b)
	if recovery != nil {
		res.ReviewOutput = &ReviewOutputDiagnostics{
			Status:   PipelineStatusCompleted,
			Recovery: recovery,
		}
	}
	return res
}

func combineReviewRawOutputs(first, second string) (string, bool) {
	first, firstTruncated := truncateReviewOutputTail(first, reviewRawAttemptLimit)
	second, secondTruncated := truncateReviewOutputTail(second, reviewRawAttemptLimit)
	first = strings.TrimSpace(first)
	second = strings.TrimSpace(second)
	truncated := firstTruncated || secondTruncated
	var raw string
	if first == "" {
		raw = second
	} else if second == "" {
		raw = first
	} else {
		raw = first + "\n\n--- strict review retry raw output ---\n\n" + second
	}
	raw, combinedTruncated := truncateReviewOutputTail(raw, reviewRawCombinedLimit)
	return raw, truncated || combinedTruncated
}

func reviewOutputDiagnostics(first string, firstErr error, firstRecovery *ReviewRecovery, second string, secondErr error, secondRecovery *ReviewRecovery, combined string, combinedTruncated bool) *ReviewOutputDiagnostics {
	firstRaw, firstTruncated := truncateReviewOutputTail(first, reviewRawAttemptLimit)
	secondRaw, secondTruncated := truncateReviewOutputTail(second, reviewRawAttemptLimit)
	return &ReviewOutputDiagnostics{
		FailureKind:       PipelineFailureProviderOutput,
		Status:            PipelineStatusManualReview,
		CombinedRaw:       combined,
		CombinedTruncated: combinedTruncated,
		LastError:         secondErr.Error(),
		RecoveryHint:      "Manual review required: provider returned unparsable ReviewVerdict output after strict JSON retry.",
		Recovery:          secondRecovery,
		Attempts: []ReviewOutputAttempt{
			{Name: "initial", Raw: firstRaw, Truncated: firstTruncated, Error: firstErr.Error(), Recovery: firstRecovery},
			{Name: "strict_retry", Raw: secondRaw, Truncated: secondTruncated, Error: secondErr.Error(), Recovery: secondRecovery},
		},
	}
}

// truncateReviewOutput keeps the HEAD of the output. Used only where the leading
// text is what matters — e.g. the strict-retry prompt prefix that tells the model
// what its previous (failed) response "started with".
func truncateReviewOutput(s string, max int) (string, bool) {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return s, false
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s, false
	}
	marker := []rune(reviewRawTruncateMarker)
	keep := max - len(marker)
	if keep < 0 {
		keep = max
		marker = nil
	}
	return string(runes[:keep]) + string(marker), true
}

// truncateReviewOutputTail preserves both a head slice (for context) and, more
// importantly, the TAIL of the output, eliding the middle. Verbose providers emit
// the verdict JSON at the very end after echoing the prompt, so a head-only cap
// would drop exactly the part an operator (or the parser's persisted sample) needs
// (#187). The budget is biased toward the tail for that reason.
func truncateReviewOutputTail(s string, max int) (string, bool) {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return s, false
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s, false
	}
	marker := []rune(reviewRawTruncateMarker)
	budget := max - len(marker)
	if budget <= 0 {
		// No room for a marker; keep the tail so the verdict still survives.
		return string(runes[len(runes)-max:]), true
	}
	tail := budget * 2 / 3
	head := budget - tail
	return string(runes[:head]) + string(marker) + string(runes[len(runes)-tail:]), true
}

func buildStrictReviewRetryPrompt(raw string, parseErr error) string {
	// Echo only a tiny prefix of the prior output for context. Embedding the
	// full prose dump made the model more likely to repeat it; a short sample
	// is enough to identify the failed response.
	prefix, _ := truncateReviewOutput(raw, reviewStrictRetryPrefixLimit)
	return fmt.Sprintf(`STOP. Output exactly one top-level JSON object. No markdown, no code fences, no prose, no transcript.

Your previous response could not be parsed (%s). It started with:
%s

Reply with ONLY the JSON object:
- First character must be { and last character must be }.
- No array, string, number, boolean, or null at the top level.
- Top-level fields, exactly: all_met, summary, acceptance_criteria, blocking_issues, suggestions.
- Include every field; use [] for a required list with no items.
- Set all_met to true ONLY if every acceptance criterion is fully met.`, parseErr, prefix)
}

func runAgentStageOnce(ctx context.Context, cfg PipelineConfig, agent codegen.Agent, stage, workDir, prompt string, opts ...codegen.RunOption) (*StageResult, error) {
	res, err := agent.Run(ctx, prompt, workDir, opts...)
	out := strings.TrimSpace(res.Output)
	sr := &StageResult{Result: out, Output: res.Output, ExitCode: res.ExitCode}
	if err != nil {
		// Session/usage-limit is checked before the short rate-limit signal so a
		// long reset-aware quota classifies distinctly (#200).
		if IsSessionLimitError(res.Output, err.Error()) {
			return sr, fmt.Errorf("%w: %s", ErrSessionLimited, truncate(res.Output+" "+err.Error(), 300))
		}
		if IsRateLimitError(cfg.Provider, res.Output, err.Error()) {
			return sr, fmt.Errorf("%w: %s", ErrRateLimited, truncate(res.Output+" "+err.Error(), 300))
		}
		// Otherwise unclassified (opaque exit-1 / generic error): fold the
		// provider's output into the surfaced error so its real message (e.g.
		// codex's "Input exceeds the maximum length ... code -32602") is present
		// for classification and audit instead of being masked as a bare
		// "exit code 1" (#210), then probe provider auth so an out-of-quota /
		// logged-out CLI is reported as its own class rather than a
		// self-healing transient (#212).
		surfaced := err
		if out != "" {
			surfaced = fmt.Errorf("%w: %s", err, truncate(out, 500))
		}
		return sr, classifyProviderExit(ctx, cfg.Provider, res.Output, surfaced)
	}
	if res.ExitCode != 0 {
		if IsSessionLimitError(res.Output) {
			return sr, fmt.Errorf("%w: %s", ErrSessionLimited, truncate(res.Output, 300))
		}
		if IsRateLimitError(cfg.Provider, res.Output) {
			return sr, fmt.Errorf("%w: %s", ErrRateLimited, truncate(res.Output, 300))
		}
		genericErr := fmt.Errorf("%s exited %d: %s", agent.Name(), res.ExitCode, truncate(res.Output, 500))
		return sr, classifyProviderExit(ctx, cfg.Provider, res.Output, genericErr)
	}
	return sr, nil
}

// classifyProviderExit inspects an otherwise-unclassified non-zero provider
// exit and, when a bounded auth probe reports the provider CLI is not logged in,
// wraps the original error as ErrProviderAuthExhausted so it classifies as
// ClassProviderAuth (terminal) rather than a retryable transient. Session/rate
// limits are already handled by the callers, so this only runs on a generic
// exit; it probes at most once per attempt and, on any probe ambiguity (probe
// error, healthy login, or an unknown provider), leaves the original error
// untouched so a genuine transient still retries (#212).
func classifyProviderExit(ctx context.Context, provider Provider, output string, origErr error) error {
	if origErr == nil {
		return nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, providerAuthProbeTimeout)
	defer cancel()
	status, err := probeProviderAuth(probeCtx, provider)
	if err != nil || status == nil {
		// Probe itself failed or is unavailable: don't over-claim auth
		// exhaustion; keep the original (retryable) error.
		return origErr
	}
	if status.LoggedIn {
		return origErr
	}
	detail := strings.TrimSpace(status.Detail)
	if detail == "" {
		detail = truncate(output, 300)
	}
	return fmt.Errorf("%w: %s: %s: %w", ErrProviderAuthExhausted, normalizeProvider(provider), truncate(detail, 300), origErr)
}

func IsRateLimitError(_ Provider, outputs ...string) bool {
	for _, s := range outputs {
		lower := strings.ToLower(s)
		if strings.Contains(lower, "rate limit") ||
			strings.Contains(lower, "rate_limit") ||
			strings.Contains(lower, "overloaded") ||
			strings.Contains(lower, "429") ||
			strings.Contains(lower, "capacity") ||
			strings.Contains(lower, "slow down") ||
			strings.Contains(lower, "too many requests") ||
			strings.Contains(lower, "quota") ||
			strings.Contains(lower, "resource exhausted") ||
			strings.Contains(lower, "hit your limit") ||
			strings.Contains(lower, "usage limit") ||
			strings.Contains(lower, "you've hit") ||
			strings.Contains(lower, "limit · resets") ||
			strings.Contains(lower, "limit. resets") ||
			(strings.Contains(lower, "limit") && strings.Contains(lower, "resets")) {
			return true
		}
	}
	return false
}

// IsSessionLimitError reports whether any output looks like a longer-lived
// session / usage / weekly quota limit (as opposed to a short-lived rate
// limit). The CLIs emit wording such as "usage limit resets available …",
// "session limit reached", or "weekly limit". Callers classify these as
// ClassSessionLimit so they get a reset-aware wait or a provider failover (#200).
func IsSessionLimitError(outputs ...string) bool {
	for _, s := range outputs {
		lower := strings.ToLower(s)
		for _, needle := range []string{
			"usage limit reset",
			"usage limit reached",
			"usage limit resets available",
			"session limit",
			"weekly limit",
			"limit resets available",
			"resets available",
		} {
			if strings.Contains(lower, needle) {
				return true
			}
		}
	}
	return false
}

type AuthStatus struct {
	Provider Provider `json:"provider"`
	LoggedIn bool     `json:"logged_in"`
	Detail   string   `json:"detail,omitempty"`
}

func ProviderAuthStatus(ctx context.Context, p Provider) (*AuthStatus, error) {
	provider := normalizeProvider(p)
	switch provider {
	case ProviderClaude:
		out, err := runAuth(ctx, "claude", "auth", "status")
		return &AuthStatus{Provider: provider, LoggedIn: err == nil, Detail: strings.TrimSpace(out)}, nil
	case ProviderCodex:
		out, err := runAuth(ctx, "codex", "login", "status")
		return &AuthStatus{Provider: provider, LoggedIn: err == nil, Detail: strings.TrimSpace(out)}, nil
	case ProviderGemini:
		if os.Getenv("GEMINI_API_KEY") != "" {
			return &AuthStatus{Provider: provider, LoggedIn: true, Detail: "GEMINI_API_KEY is set"}, nil
		}
		return &AuthStatus{Provider: provider, LoggedIn: false, Detail: "unknown: gemini relies on OAuth or GEMINI_API_KEY"}, nil
	case ProviderOpenCode:
		out, err := runAuth(ctx, "opencode", "auth", "list")
		return &AuthStatus{Provider: provider, LoggedIn: err == nil, Detail: strings.TrimSpace(out)}, nil
	default:
		return nil, fmt.Errorf("unknown provider %q", p)
	}
}

func ProviderAuthLogin(ctx context.Context, p Provider) (string, error) {
	switch normalizeProvider(p) {
	case ProviderClaude:
		return runAuth(ctx, "claude", "auth", "login")
	case ProviderCodex:
		return runAuth(ctx, "codex", "login")
	case ProviderGemini:
		return "", fmt.Errorf("gemini auth is managed by OAuth or GEMINI_API_KEY")
	case ProviderOpenCode:
		return runAuth(ctx, "opencode", "auth", "login")
	default:
		return "", fmt.Errorf("unknown provider %q", p)
	}
}

func ProviderAuthLogout(ctx context.Context, p Provider) (string, error) {
	switch normalizeProvider(p) {
	case ProviderClaude:
		return runAuth(ctx, "claude", "auth", "logout")
	case ProviderCodex:
		return runAuth(ctx, "codex", "logout")
	case ProviderGemini:
		return "", fmt.Errorf("gemini auth is managed by OAuth or GEMINI_API_KEY")
	case ProviderOpenCode:
		return runAuth(ctx, "opencode", "auth", "logout")
	default:
		return "", fmt.Errorf("unknown provider %q", p)
	}
}

func runAuth(ctx context.Context, bin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	if bin == "codex" && len(args) == 2 && args[0] == "login" && args[1] == "status" {
		if home := strings.TrimSpace(os.Getenv("AGENT_CODEX_AUTH_HOME")); home != "" {
			if err := verifyCodexProfile(home, os.Getenv("AGENT_CODEX_ACCOUNT_EMAIL")); err != nil {
				return "", err
			}
			for _, kv := range os.Environ() {
				if !strings.HasPrefix(kv, "CODEX_HOME=") && !strings.HasPrefix(kv, "CODEX_API_KEY=") && !strings.HasPrefix(kv, "OPENAI_API_KEY=") {
					cmd.Env = append(cmd.Env, kv)
				}
			}
			cmd.Env = append(cmd.Env, "CODEX_HOME="+home)
		}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", bin, strings.Join(args, " "), err, truncate(string(out), 300))
	}
	return string(out), nil
}
