package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"

	codegen "github.com/teslashibe/codegen-go"
)

func TestBuildAgent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider Provider
		mode     StageMode
		wantName string
	}{
		{"default claude read", "", ModeReadOnly, "claude-code"},
		{"claude write", ProviderClaude, ModeWrite, "claude-code"},
		{"codex read", ProviderCodex, ModeReadOnly, "codex"},
		{"gemini write", ProviderGemini, ModeWrite, "gemini"},
		{"opencode write", ProviderOpenCode, ModeWrite, "opencode"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			agent, opts, err := BuildAgent(tc.provider, "model-x", tc.mode)
			if err != nil {
				t.Fatalf("BuildAgent: %v", err)
			}
			if agent.Name() != tc.wantName {
				t.Fatalf("Name() = %q, want %q", agent.Name(), tc.wantName)
			}
			if len(opts) == 0 {
				t.Fatal("expected stage options")
			}
		})
	}
}

func TestIsRateLimitError(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"HTTP 429 too many requests",
		"resource exhausted",
		"quota exceeded",
		"You've hit your limit · resets 7pm",
	} {
		if !IsRateLimitError(ProviderCodex, text) {
			t.Fatalf("expected rate limit match for %q", text)
		}
	}
	if IsRateLimitError(ProviderGemini, "syntax error") {
		t.Fatal("unexpected rate limit match")
	}
}

func TestIsSessionLimitError(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"You've hit your usage limit. usage limit resets available at 9am",
		"session limit reached, try again later",
		"weekly limit reached",
		"usage limit reset in 3h",
	} {
		if !IsSessionLimitError(text) {
			t.Fatalf("expected session limit match for %q", text)
		}
	}
	// A short rate limit / overload is not a session limit.
	for _, text := range []string{
		"HTTP 429 too many requests",
		"provider overloaded, slow down",
		"syntax error",
	} {
		if IsSessionLimitError(text) {
			t.Fatalf("unexpected session limit match for %q", text)
		}
	}
}

func TestRunReviewStageRetriesWithStrictJSONInstructions(t *testing.T) {
	t.Parallel()

	agent := &fakeReviewAgent{
		outputs: []string{
			"[]",
			validReviewVerdictJSON("ok", true),
		},
	}
	res, err := runReviewStage(context.Background(), PipelineConfig{Provider: ProviderCodex}, agent, "review prompt", t.TempDir())
	if err != nil {
		t.Fatalf("runReviewStage: %v", err)
	}
	if len(agent.prompts) != 2 {
		t.Fatalf("calls = %d, want 2", len(agent.prompts))
	}
	if !strings.Contains(agent.prompts[1], "exactly one top-level JSON object") {
		t.Fatalf("strict retry prompt missing JSON-only instruction:\n%s", agent.prompts[1])
	}
	if res.Output != agent.outputs[1] {
		t.Fatalf("raw output = %q, want final output %q", res.Output, agent.outputs[1])
	}
	v, err := parseReviewVerdictResult(res)
	if err != nil {
		t.Fatalf("parse result: %v", err)
	}
	if !v.AllMet || v.Summary != "ok" {
		t.Fatalf("verdict = %#v", v)
	}
}

func TestRunReviewStageRecoversWrappedVerdictWithoutRetry(t *testing.T) {
	t.Parallel()

	agent := &fakeReviewAgent{
		outputs: []string{
			"OpenAI Codex v0.141.0\n--------\nreview transcript\n" + validReviewVerdictJSON("ok", true),
		},
	}
	res, err := runReviewStage(context.Background(), PipelineConfig{Provider: ProviderCodex}, agent, "review prompt", t.TempDir())
	if err != nil {
		t.Fatalf("runReviewStage: %v", err)
	}
	if len(agent.prompts) != 1 {
		t.Fatalf("calls = %d, want 1", len(agent.prompts))
	}
	if res.ReviewOutput == nil || res.ReviewOutput.Recovery == nil {
		t.Fatalf("missing recovery diagnostics: %#v", res.ReviewOutput)
	}
	if res.ReviewOutput.Recovery.Strategy != "prose_wrapped_json_object" {
		t.Fatalf("recovery = %#v", res.ReviewOutput.Recovery)
	}
	v, err := parseReviewVerdictResult(res)
	if err != nil {
		t.Fatalf("parse result: %v", err)
	}
	if !v.AllMet || v.Summary != "ok" {
		t.Fatalf("verdict = %#v", v)
	}
}

func TestRunReviewStageRecoversFencedVerdictWithoutRetry(t *testing.T) {
	t.Parallel()

	agent := &fakeReviewAgent{
		outputs: []string{
			"Here is my review of the PR.\n\n```json\n" + validReviewVerdictJSON("ok", true) + "\n```\n\nThat concludes the review.",
		},
	}
	res, err := runReviewStage(context.Background(), PipelineConfig{Provider: ProviderCodex}, agent, "review prompt", t.TempDir())
	if err != nil {
		t.Fatalf("runReviewStage: %v", err)
	}
	if len(agent.prompts) != 1 {
		t.Fatalf("calls = %d, want 1 (no strict retry)", len(agent.prompts))
	}
	if res.ReviewOutput == nil || res.ReviewOutput.Recovery == nil {
		t.Fatalf("missing recovery diagnostics: %#v", res.ReviewOutput)
	}
	if res.ReviewOutput.Recovery.Strategy != "fenced_json" {
		t.Fatalf("recovery strategy = %q, want fenced_json", res.ReviewOutput.Recovery.Strategy)
	}
	v, err := parseReviewVerdictResult(res)
	if err != nil {
		t.Fatalf("parse result: %v", err)
	}
	if !v.AllMet || v.Summary != "ok" {
		t.Fatalf("verdict = %#v", v)
	}
}

func TestRunReviewStageRecoversProseBeforeJSONWithoutRetry(t *testing.T) {
	t.Parallel()

	prose := strings.Repeat("OpenAI Codex review transcript line that precedes the verdict.\n", 200)
	agent := &fakeReviewAgent{
		outputs: []string{
			prose + "\n" + validReviewVerdictJSON("ok", true),
		},
	}
	res, err := runReviewStage(context.Background(), PipelineConfig{Provider: ProviderCodex}, agent, "review prompt", t.TempDir())
	if err != nil {
		t.Fatalf("runReviewStage: %v", err)
	}
	if len(agent.prompts) != 1 {
		t.Fatalf("calls = %d, want 1 (no strict retry)", len(agent.prompts))
	}
	v, err := parseReviewVerdictResult(res)
	if err != nil {
		t.Fatalf("parse result: %v", err)
	}
	if !v.AllMet || v.Summary != "ok" {
		t.Fatalf("verdict = %#v", v)
	}
}

func TestRunReviewStageRecoversCodexPromptEchoWithoutRetry(t *testing.T) {
	t.Parallel()

	// End-to-end: a verbose Codex output that echoes the whole review prompt plus a
	// session header and closes with the real verdict parses on the first attempt,
	// so a clean PR is never routed to the strict retry or manual_review (#187).
	issue := &Issue{Number: 187, Title: "verbose echo", Body: "body"}
	promptEcho := buildReviewPrompt("owner/repo", issue, "the plan", "the diff", nil, 1)
	trailing := validReviewVerdictJSON("clean and CI green", true)
	out := "OpenAI Codex v0.141.0\n--------\nmodel: gpt-5.5\n--------\n" + promptEcho + "\n\ncodex\n" + trailing
	agent := &fakeReviewAgent{outputs: []string{out}}
	res, err := runReviewStage(context.Background(), PipelineConfig{Provider: ProviderCodex}, agent, "review prompt", t.TempDir())
	if err != nil {
		t.Fatalf("runReviewStage: %v", err)
	}
	if len(agent.prompts) != 1 {
		t.Fatalf("calls = %d, want 1 (no strict retry)", len(agent.prompts))
	}
	v, err := parseReviewVerdictResult(res)
	if err != nil {
		t.Fatalf("parse result: %v", err)
	}
	if !v.AllMet || v.Summary != "clean and CI green" {
		t.Fatalf("verdict = %#v", v)
	}
}

func TestRunReviewStageOversizedProseOnlyFails(t *testing.T) {
	t.Parallel()

	// Verbose prose with no JSON object at all: not recoverable, and the strict
	// retry also fails. This mirrors the observed provider behaviour.
	prose := strings.Repeat("O verbose review prose with no json object whatsoever ", reviewRawAttemptLimit)
	agent := &fakeReviewAgent{outputs: []string{prose, prose}}
	res, err := runReviewStage(context.Background(), PipelineConfig{Provider: ProviderCodex}, agent, "review prompt", t.TempDir())
	if !errors.Is(err, ErrReviewVerdictInvalid) {
		t.Fatalf("error = %v, want ErrReviewVerdictInvalid", err)
	}
	if len(agent.prompts) != 2 {
		t.Fatalf("calls = %d, want 2", len(agent.prompts))
	}
	if res == nil || res.ReviewOutput == nil {
		t.Fatalf("missing review diagnostics: %#v", res)
	}
	if res.ReviewOutput.Recovery == nil || res.ReviewOutput.Recovery.RejectedReason == "" {
		t.Fatalf("expected populated recovery rejection: %#v", res.ReviewOutput.Recovery)
	}
}

func TestRunReviewStageReturnsRetryableFailureWithRawOutput(t *testing.T) {
	t.Parallel()

	agent := &fakeReviewAgent{outputs: []string{"[]", "not json"}}
	res, err := runReviewStage(context.Background(), PipelineConfig{Provider: ProviderCodex}, agent, "review prompt", t.TempDir())
	if !errors.Is(err, ErrReviewVerdictInvalid) {
		t.Fatalf("error = %v, want ErrReviewVerdictInvalid", err)
	}
	if len(agent.prompts) != 2 {
		t.Fatalf("calls = %d, want 2", len(agent.prompts))
	}
	if res == nil {
		t.Fatal("expected StageResult")
	}
	if !strings.Contains(res.Output, "[]") || !strings.Contains(res.Output, "not json") {
		t.Fatalf("raw output did not preserve both attempts: %q", res.Output)
	}
	if !strings.Contains(err.Error(), "strict retry") {
		t.Fatalf("error = %q, want strict retry context", err.Error())
	}
	if res.ReviewOutput == nil || res.ReviewOutput.FailureKind != PipelineFailureProviderOutput {
		t.Fatalf("review diagnostics = %#v", res.ReviewOutput)
	}
	if len(res.ReviewOutput.Attempts) != 2 || res.ReviewOutput.Status != PipelineStatusManualReview {
		t.Fatalf("review attempts = %#v", res.ReviewOutput)
	}
	if res.ReviewOutput.Recovery == nil || res.ReviewOutput.Recovery.RejectedReason == "" {
		t.Fatalf("missing recovery rejection diagnostics: %#v", res.ReviewOutput.Recovery)
	}
}

func TestRunReviewStageTruncatesHugeRawOutput(t *testing.T) {
	t.Parallel()

	huge := strings.Repeat("review prose ", reviewRawAttemptLimit*2)
	agent := &fakeReviewAgent{outputs: []string{huge, huge}}
	res, err := runReviewStage(context.Background(), PipelineConfig{Provider: ProviderCodex}, agent, "review prompt", t.TempDir())
	if !errors.Is(err, ErrReviewVerdictInvalid) {
		t.Fatalf("error = %v, want ErrReviewVerdictInvalid", err)
	}
	if res == nil || res.ReviewOutput == nil {
		t.Fatalf("missing review diagnostics: %#v", res)
	}
	if !res.ReviewOutput.CombinedTruncated {
		t.Fatalf("expected combined truncation: %#v", res.ReviewOutput)
	}
	if len([]rune(res.Output)) > reviewRawCombinedLimit {
		t.Fatalf("output length = %d, want <= %d", len([]rune(res.Output)), reviewRawCombinedLimit)
	}
	for _, attempt := range res.ReviewOutput.Attempts {
		if !attempt.Truncated {
			t.Fatalf("attempt was not truncated: %#v", attempt)
		}
		if len([]rune(attempt.Raw)) > reviewRawAttemptLimit {
			t.Fatalf("attempt length = %d, want <= %d", len([]rune(attempt.Raw)), reviewRawAttemptLimit)
		}
	}
}

type fakeReviewAgent struct {
	outputs []string
	errs    []error
	prompts []string
}

func (f *fakeReviewAgent) Name() string { return "fake-review" }

func (f *fakeReviewAgent) Run(_ context.Context, prompt string, _ string, _ ...codegen.RunOption) (codegen.Result, error) {
	f.prompts = append(f.prompts, prompt)
	i := len(f.prompts) - 1
	var out string
	if i < len(f.outputs) {
		out = f.outputs[i]
	}
	var err error
	if i < len(f.errs) {
		err = f.errs[i]
	}
	return codegen.Result{Output: out, ExitCode: 0}, err
}

// fakeExitAgent returns a fixed exit code / output / error so runAgentStageOnce
// can be driven with an opaque non-zero exit (the auth/quota case in #212).
type fakeExitAgent struct {
	output   string
	exitCode int
	err      error
}

func (f *fakeExitAgent) Name() string { return "fake-exit" }

func (f *fakeExitAgent) Run(_ context.Context, _ string, _ string, _ ...codegen.RunOption) (codegen.Result, error) {
	return codegen.Result{Output: f.output, ExitCode: f.exitCode}, f.err
}

// withProbeProviderAuth swaps the package-level auth-probe seam for the duration
// of a test and restores it afterward.
func withProbeProviderAuth(t *testing.T, fn func(context.Context, Provider) (*AuthStatus, error)) {
	t.Helper()
	orig := probeProviderAuth
	probeProviderAuth = fn
	t.Cleanup(func() { probeProviderAuth = orig })
}

// TestRunAgentStageOnceProbesAuthOnOpaqueExit covers AC1: an opaque non-zero
// exit whose auth probe reports the CLI logged out classifies as
// ErrProviderAuthExhausted (ClassProviderAuth) rather than a generic transient.
func TestRunAgentStageOnceProbesAuthOnOpaqueExit(t *testing.T) {
	withProbeProviderAuth(t, func(_ context.Context, p Provider) (*AuthStatus, error) {
		return &AuthStatus{Provider: p, LoggedIn: false, Detail: "claude: not logged in"}, nil
	})

	cfg := PipelineConfig{Provider: ProviderClaude}
	agent := &fakeExitAgent{output: "exit status 1", exitCode: 1}
	_, err := runAgentStageOnce(context.Background(), cfg, agent, "code", t.TempDir(), "prompt")
	if !errors.Is(err, ErrProviderAuthExhausted) {
		t.Fatalf("err = %v, want ErrProviderAuthExhausted", err)
	}
	if ClassifyError(err) != ClassProviderAuth {
		t.Fatalf("class = %v, want ClassProviderAuth", ClassifyError(err))
	}
	if ClassifyError(err).Retryable() {
		t.Fatalf("ClassProviderAuth must be non-retryable")
	}
}

// TestRunAgentStageOnceProbesAuthOnGenericError covers the err!=nil branch: a
// generic (non-limit) error with a logged-out probe also classifies as
// auth-exhausted.
func TestRunAgentStageOnceProbesAuthOnGenericError(t *testing.T) {
	withProbeProviderAuth(t, func(_ context.Context, p Provider) (*AuthStatus, error) {
		return &AuthStatus{Provider: p, LoggedIn: false, Detail: "not authenticated"}, nil
	})

	cfg := PipelineConfig{Provider: ProviderClaude}
	agent := &fakeExitAgent{output: "boom", exitCode: 0, err: errors.New("exit status 1")}
	_, err := runAgentStageOnce(context.Background(), cfg, agent, "code", t.TempDir(), "prompt")
	if !errors.Is(err, ErrProviderAuthExhausted) {
		t.Fatalf("err = %v, want ErrProviderAuthExhausted", err)
	}
}

// TestRunAgentStageOnceHealthyAuthStaysTransient is the control case: an opaque
// exit-1 with a healthy (logged-in) probe stays a plain transient error so a
// genuine blip still retries.
func TestRunAgentStageOnceHealthyAuthStaysTransient(t *testing.T) {
	withProbeProviderAuth(t, func(_ context.Context, p Provider) (*AuthStatus, error) {
		return &AuthStatus{Provider: p, LoggedIn: true, Detail: "logged in"}, nil
	})

	cfg := PipelineConfig{Provider: ProviderClaude}
	agent := &fakeExitAgent{output: "transient crash", exitCode: 1}
	_, err := runAgentStageOnce(context.Background(), cfg, agent, "code", t.TempDir(), "prompt")
	if err == nil {
		t.Fatal("expected an error")
	}
	if errors.Is(err, ErrProviderAuthExhausted) {
		t.Fatalf("healthy auth must not classify as auth-exhausted: %v", err)
	}
	if ClassifyError(err) != ClassTransient {
		t.Fatalf("class = %v, want ClassTransient", ClassifyError(err))
	}
}

// TestRunAgentStageOnceProbeErrorStaysTransient confirms a probe that itself
// errors (auth check unavailable) does not over-claim auth exhaustion.
func TestRunAgentStageOnceProbeErrorStaysTransient(t *testing.T) {
	withProbeProviderAuth(t, func(_ context.Context, _ Provider) (*AuthStatus, error) {
		return nil, errors.New("auth probe unavailable")
	})

	cfg := PipelineConfig{Provider: ProviderClaude}
	agent := &fakeExitAgent{output: "exit status 1", exitCode: 1}
	_, err := runAgentStageOnce(context.Background(), cfg, agent, "code", t.TempDir(), "prompt")
	if errors.Is(err, ErrProviderAuthExhausted) {
		t.Fatalf("probe error must not classify as auth-exhausted: %v", err)
	}
	if ClassifyError(err) != ClassTransient {
		t.Fatalf("class = %v, want ClassTransient", ClassifyError(err))
	}
}

// TestRunAgentStageOnceSurfacesCodexLengthError covers AC3 + AC2 (#210): when
// codex rejects an oversized prompt with its length-limit message on stderr (the
// err path), that message is folded into the surfaced error so it classifies as
// deterministic and is no longer masked as a bare "exit code 1".
func TestRunAgentStageOnceSurfacesCodexLengthError(t *testing.T) {
	withProbeProviderAuth(t, func(_ context.Context, p Provider) (*AuthStatus, error) {
		return &AuthStatus{Provider: p, LoggedIn: true, Detail: "logged in"}, nil
	})

	cfg := PipelineConfig{Provider: ProviderCodex}
	agent := &fakeExitAgent{
		output:   "Error: turn/start: turn/start failed: Input exceeds the maximum length of 1048576 characters. (code -32602)",
		exitCode: 0,
		err:      errors.New("exit status 1"),
	}
	_, err := runAgentStageOnce(context.Background(), cfg, agent, "code", t.TempDir(), "prompt")
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "Input exceeds the maximum length") {
		t.Fatalf("surfaced error must retain codex length message, got: %v", err)
	}
	if ClassifyError(err) != ClassDeterministic {
		t.Fatalf("class = %v, want ClassDeterministic (non-retryable)", ClassifyError(err))
	}
	if ClassifyError(err).Retryable() {
		t.Fatalf("codex length-limit error must be non-retryable")
	}
}
