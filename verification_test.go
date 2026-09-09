package pipeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	codegen "github.com/teslashibe/codegen-go"
)

func TestHostVerificationFailureRequiresExplicitRecovery(t *testing.T) {
	state := &PipelineState{Status: PipelineStatusFailed, Stage: "review", FailureKind: PipelineFailureHostVerification, Error: "host check failed"}
	failure := ClassifySupervisorFailure(state, SupervisorConfig{})
	if failure.RecoveryAction != SupervisorRecoveryRequestHumanInput || failure.HardeningEligible || supervisorFailedIsTransient(state) {
		t.Fatalf("host execution failure must block without automatic retries or tickets: %#v", failure)
	}
	clearReviewFailureDiagnostics(state, nil)
	if state.FailureKind != "" {
		t.Fatalf("successful review retained stale host failure: %s", state.FailureKind)
	}
}

func TestHostVerificationPassesWithPrivateBoundedEvidence(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	report, err := (HostVerificationService{}).RunHostVerification(context.Background(), HostVerificationRequest{
		RepoDir:   repo,
		SourceRef: "HEAD",
		Config: HostVerificationConfig{Commands: []HostVerificationCommand{{
			Target:  "api/package",
			Command: `printf 'verification ok\n'; test -d "$AGENT_VERIFICATION_SCRATCH_DIR"; test "$AGENT_VERIFICATION_TARGET" = "api/package"`,
		}}},
	})
	if err != nil {
		t.Fatalf("RunHostVerification: %v", err)
	}
	if report == nil || !report.Valid || report.Status != HostVerificationReportPassed {
		t.Fatalf("report = %#v, want valid pass", report)
	}
	if report.CommitSHA == "" || report.TreeSHA == "" || report.ConfigSHA256 == "" || report.CommandSetSHA256 == "" || report.LogSHA256 == "" {
		t.Fatalf("missing source/config/log hashes: %#v", report)
	}
	if len(report.Commands) != 1 || report.Commands[0].Status != HostVerificationCommandPassed {
		t.Fatalf("commands = %#v", report.Commands)
	}
	if report.Commands[0].OutputSummary != "verification ok" {
		t.Fatalf("output summary = %q", report.Commands[0].OutputSummary)
	}
	if pathWithin(repo, report.ScratchDir) {
		t.Fatalf("scratch directory is inside checkout: %q", report.ScratchDir)
	}
	if mode := fileMode(t, report.ScratchDir); mode.Perm() != 0o700 {
		t.Fatalf("scratch mode = %o, want 700", mode.Perm())
	}
	if pathWithin(repo, report.Commands[0].LogPath) {
		t.Fatalf("log path is inside checkout: %q", report.Commands[0].LogPath)
	}
	if mode := fileMode(t, report.Commands[0].LogPath); mode.Perm() != 0o600 {
		t.Fatalf("log mode = %o, want 600", mode.Perm())
	}
	if err := CheckHostVerificationFreshness(context.Background(), report); err != nil {
		t.Fatalf("freshness check: %v", err)
	}
}

func TestHostVerificationFailureStopsTheExplicitCommandList(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	report, err := (HostVerificationService{}).RunHostVerification(context.Background(), HostVerificationRequest{
		RepoDir: repo,
		Config: HostVerificationConfig{Commands: []HostVerificationCommand{
			{Target: "package/failing", Command: `printf 'bad output'; exit 7`, TimeoutSeconds: 2},
			{Target: "package/should-not-run", Command: `touch should-not-run`},
		}},
	})
	if err != nil {
		t.Fatalf("RunHostVerification: %v", err)
	}
	if report.Valid || report.Status != HostVerificationReportFailed {
		t.Fatalf("report = %#v, want failed", report)
	}
	if len(report.Commands) != 1 || report.Commands[0].ExitCode != 7 || report.Commands[0].Status != HostVerificationCommandFailed {
		t.Fatalf("commands = %#v", report.Commands)
	}
	if _, err := os.Stat(filepath.Join(repo, "should-not-run")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second command ran or stat failed: %v", err)
	}
	if !strings.Contains(report.Commands[0].OutputSummary, "bad output") {
		t.Fatalf("failure output summary = %q", report.Commands[0].OutputSummary)
	}
}

func TestHostVerificationTimeoutKillsCommandGroup(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	started := time.Now()
	report, err := (HostVerificationService{}).RunHostVerification(context.Background(), HostVerificationRequest{
		RepoDir: repo,
		Config: HostVerificationConfig{Commands: []HostVerificationCommand{{
			Target:         "package/slow",
			Command:        `sleep 30 >/dev/null & wait`,
			TimeoutSeconds: 1,
		}}},
	})
	if err != nil {
		t.Fatalf("RunHostVerification: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 8*time.Second {
		t.Fatalf("timeout took %s; descendant process may have survived", elapsed)
	}
	if report.Valid || len(report.Commands) != 1 || report.Commands[0].Status != HostVerificationCommandTimedOut || !report.Commands[0].TimedOut {
		t.Fatalf("report = %#v, want timed out command", report)
	}
}

func TestHostVerificationCleansRedirectedGrandchildAfterParentExit(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	report, err := (HostVerificationService{}).RunHostVerification(context.Background(), HostVerificationRequest{
		RepoDir: repo,
		Config: HostVerificationConfig{Commands: []HostVerificationCommand{{
			Target:         "package/background",
			Command:        `sleep 30 >/dev/null 2>&1 & echo $! > "$AGENT_VERIFICATION_SCRATCH_DIR/child.pid"`,
			TimeoutSeconds: 3,
		}}},
	})
	if err != nil {
		t.Fatalf("RunHostVerification: %v", err)
	}
	if !report.Valid {
		t.Fatalf("report = %#v, want valid parent command", report)
	}
	pidData, err := os.ReadFile(filepath.Join(report.ScratchDir, "01-package_background", "child.pid"))
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	pid := strings.TrimSpace(string(pidData))
	if pid == "" {
		t.Fatal("child pid is empty")
	}
	// Give the TERM delivery a brief opportunity to reap the redirected child.
	for i := 0; i < 20; i++ {
		if err := exec.Command("kill", "-0", pid).Run(); err != nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("redirected grandchild %s remained alive after host command returned", pid)
}

func TestHostVerificationOutputDigestIncludesTruncatedBytes(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	report, err := (HostVerificationService{}).RunHostVerification(context.Background(), HostVerificationRequest{
		RepoDir: repo,
		Config: HostVerificationConfig{MaxOutputBytes: 32, Commands: []HostVerificationCommand{{
			Target:  "package/output",
			Command: `yes x | head -c 100000`,
		}}},
	})
	if err != nil {
		t.Fatalf("RunHostVerification: %v", err)
	}
	if report == nil || !report.Valid || len(report.Commands) != 1 {
		t.Fatalf("report = %#v, want valid output report", report)
	}
	command := report.Commands[0]
	if !command.OutputTruncated {
		t.Fatalf("command = %#v, want explicit truncation", command)
	}
	expected := bytes.Repeat([]byte("x\n"), 50000)
	sum := sha256.Sum256(expected)
	if command.OutputSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("output hash = %q, want full-stream hash %q", command.OutputSHA256, hex.EncodeToString(sum[:]))
	}
	logData, err := os.ReadFile(command.LogPath)
	if err != nil {
		t.Fatalf("read private log: %v", err)
	}
	if len(logData) > 32+len("\n[host verification output truncated]\n") {
		t.Fatalf("private log length = %d, exceeds bounded retention", len(logData))
	}
}

func TestHostVerificationCancellationCannotPassTrapExitZero(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(2 * time.Second)
		cancel()
	}()
	report, err := (HostVerificationService{}).RunHostVerification(ctx, HostVerificationRequest{
		RepoDir: repo,
		Config: HostVerificationConfig{Commands: []HostVerificationCommand{{
			Target:         "package/cancel",
			Command:        `trap 'exit 0' TERM; while :; do sleep 1; done`,
			TimeoutSeconds: 5,
		}}},
	})
	if err != nil {
		t.Fatalf("RunHostVerification: %v", err)
	}
	if report == nil || report.Valid || len(report.Commands) != 1 || report.Commands[0].Status == HostVerificationCommandPassed {
		t.Fatalf("report = %#v, want canceled command failure", report)
	}
}

func TestHostVerificationConfigReuseDoesNotMutate(t *testing.T) {
	config := HostVerificationConfig{Commands: []HostVerificationCommand{{Target: "package/reused", Command: "true"}}}
	repos := []string{newHostVerificationGitRepo(t), newHostVerificationGitRepo(t)}
	var wg sync.WaitGroup
	errs := make(chan error, len(repos))
	for _, repo := range repos {
		repo := repo
		wg.Add(1)
		go func() {
			defer wg.Done()
			report, err := (HostVerificationService{}).RunHostVerification(context.Background(), HostVerificationRequest{RepoDir: repo, Config: config})
			if err != nil {
				errs <- err
				return
			}
			if report == nil || !report.Valid {
				errs <- errors.New("concurrent reused config produced invalid evidence")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if config.TimeoutSeconds != 0 || config.MaxOutputBytes != 0 || config.Commands[0].TimeoutSeconds != 0 {
		t.Fatalf("config was mutated during normalization: %#v", config)
	}
}

func TestHostVerificationCancellationDuringSourceProbeFailsClosed(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	report, err := (HostVerificationService{}).RunHostVerification(ctx, HostVerificationRequest{
		RepoDir: repo,
		Config:  HostVerificationConfig{Commands: []HostVerificationCommand{{Target: "package/cancel", Command: "true"}}},
	})
	if err != nil {
		t.Fatalf("RunHostVerification: %v", err)
	}
	if report == nil || report.Valid || len(report.Commands) != 0 || report.FailureReason == "" {
		t.Fatalf("report = %#v, want source-probe failure", report)
	}
}

func TestHostVerificationInvalidatesSourceChanges(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	report, err := (HostVerificationService{}).RunHostVerification(context.Background(), HostVerificationRequest{
		RepoDir: repo,
		Config: HostVerificationConfig{Commands: []HostVerificationCommand{{
			Target:  "package/mutating",
			Command: `printf changed > generated.txt`,
		}}},
	})
	if err != nil {
		t.Fatalf("RunHostVerification: %v", err)
	}
	if report.Valid || report.Status != HostVerificationReportInvalidated {
		t.Fatalf("report = %#v, want invalidated", report)
	}
	if !strings.Contains(report.InvalidatedReason, "dirty") {
		t.Fatalf("invalidation reason = %q", report.InvalidatedReason)
	}
	if len(report.Commands) != 1 || report.Commands[0].Status != HostVerificationCommandPassed {
		t.Fatalf("commands = %#v, want command pass followed by source invalidation", report.Commands)
	}
}

func TestHostVerificationRejectsSourceRefMismatchAndInvalidTimeout(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	_, err := (HostVerificationService{}).RunHostVerification(context.Background(), HostVerificationRequest{
		RepoDir:        repo,
		SourceRef:      "HEAD",
		ExpectedCommit: strings.Repeat("a", 40),
		Config:         HostVerificationConfig{Commands: []HostVerificationCommand{{Target: "package/x", Command: "true"}}},
	})
	if err != nil {
		t.Fatalf("unexpected source mismatch error: %v", err)
	}
	if _, err := (HostVerificationService{}).RunHostVerification(context.Background(), HostVerificationRequest{
		RepoDir: repo,
		Config:  HostVerificationConfig{TimeoutSeconds: -1, Commands: []HostVerificationCommand{{Target: "package/x", Command: "true"}}},
	}); err == nil || !strings.Contains(err.Error(), "must not be negative") {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestHostVerificationEvidenceReachesReadOnlyReview(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	agent := &verificationReviewAgent{output: validReviewVerdictJSON("host evidence present", true)}
	result, err := runReviewStage(context.Background(), PipelineConfig{
		Provider: ProviderCodex,
		HostVerification: &HostVerificationConfig{Commands: []HostVerificationCommand{{
			Target:  "package/unit",
			Command: `printf 'host passed'`,
		}}},
	}, agent, "review this source", repo)
	if err != nil {
		t.Fatalf("runReviewStage: %v", err)
	}
	if result == nil || result.HostVerification == nil || !result.HostVerification.Valid {
		t.Fatalf("stage result evidence = %#v", result)
	}
	if len(agent.prompts) != 1 || !strings.Contains(agent.prompts[0], "HOST-OWNED VERIFICATION EVIDENCE") || !strings.Contains(agent.prompts[0], "host passed") {
		t.Fatalf("review prompt = %q", strings.Join(agent.prompts, "\n---\n"))
	}
}

func TestHostVerificationInvalidatesWhenReviewerChangesSource(t *testing.T) {
	repo := newHostVerificationGitRepo(t)
	agent := &verificationReviewAgent{
		output: validReviewVerdictJSON("host evidence present", true),
		mutate: func() {
			_ = os.WriteFile(filepath.Join(repo, "reviewer-write.txt"), []byte("unexpected\n"), 0o644)
		},
	}
	result, err := runReviewStage(context.Background(), PipelineConfig{
		Provider: ProviderCodex,
		HostVerification: &HostVerificationConfig{Commands: []HostVerificationCommand{{
			Target: "package/unit", Command: "true",
		}}},
	}, agent, "review this source", repo)
	if !errors.Is(err, ErrHostVerificationFailed) {
		t.Fatalf("runReviewStage error = %v, want host verification failure", err)
	}
	if result == nil || result.HostVerification == nil || result.HostVerification.Valid || result.HostVerification.Status != HostVerificationReportInvalidated {
		t.Fatalf("stage result evidence = %#v, want invalidated evidence", result)
	}
}

type verificationReviewAgent struct {
	output  string
	prompts []string
	mutate  func()
}

func (a *verificationReviewAgent) Name() string { return "verification-review" }

func (a *verificationReviewAgent) Run(_ context.Context, prompt, _ string, _ ...codegen.RunOption) (codegen.Result, error) {
	a.prompts = append(a.prompts, prompt)
	if a.mutate != nil {
		a.mutate()
	}
	return codegen.Result{Output: a.output}, nil
}

func newHostVerificationGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitHostVerification(t, dir, "init", "-b", "main")
	gitHostVerification(t, dir, "config", "user.email", "verification@example.invalid")
	gitHostVerification(t, dir, "config", "user.name", "verification")
	if err := os.WriteFile(filepath.Join(dir, "source.txt"), []byte("source\n"), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	gitHostVerification(t, dir, "add", "source.txt")
	gitHostVerification(t, dir, "commit", "-m", "initial")
	return dir
}

func gitHostVerification(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode()
}
