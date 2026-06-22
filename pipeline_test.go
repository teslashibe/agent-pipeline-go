package pipeline

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	codegen "github.com/teslashibe/codegen-go"
)

// fakeAgent is a stub codegen.Agent that returns canned outputs based on the
// prompt, so the pipeline can run end-to-end without any real CLI.
type fakeAgent struct {
	mu        *sync.Mutex
	calls     *[]string
	verdicts  []string
	verdictIx *int
}

func (f *fakeAgent) Name() string { return "fake" }

func (f *fakeAgent) Run(ctx context.Context, prompt, workDir string, opts ...codegen.RunOption) (codegen.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case strings.Contains(prompt, "planning the implementation"):
		*f.calls = append(*f.calls, "plan")
		return codegen.Result{Output: "## User Stories\n- US1\n\n## Acceptance Criteria\n- [ ] AC1\n\n## Implementation Plan\n1. do it"}, nil
	case strings.Contains(prompt, "implementing GitHub issue"):
		*f.calls = append(*f.calls, "code")
		return codegen.Result{Output: "implemented and pushed"}, nil
	case strings.Contains(prompt, "reviewing a pull request"):
		*f.calls = append(*f.calls, "review")
		v := f.verdicts[*f.verdictIx]
		if *f.verdictIx < len(f.verdicts)-1 {
			*f.verdictIx++
		}
		return codegen.Result{Output: "Here is my verdict:\n" + v}, nil
	case strings.Contains(prompt, "fixing review findings"):
		*f.calls = append(*f.calls, "fix")
		return codegen.Result{Output: "fixed the blocking issues"}, nil
	}
	return codegen.Result{Output: "unrecognized"}, nil
}

// installFakeAgent overrides agentBuilder to return a fakeAgent and restores it
// after the test.
func installFakeAgent(t *testing.T, verdicts []string) *[]string {
	t.Helper()
	orig := agentBuilder
	var mu sync.Mutex
	var calls []string
	ix := 0
	agentBuilder = func(p Provider, model string, mode StageMode) (codegen.Agent, []codegen.RunOption, error) {
		return &fakeAgent{mu: &mu, calls: &calls, verdicts: verdicts, verdictIx: &ix}, nil, nil
	}
	t.Cleanup(func() { agentBuilder = orig })
	return &calls
}

// installPipelineGH stubs ghExec for a full pipeline run: the first branch
// compare reports no commits (so the code stage runs), later compares report
// commits (so the PR opens), and pr create / pr diff return canned values.
func installPipelineGH(t *testing.T) {
	t.Helper()
	orig := ghExec
	var mu sync.Mutex
	compareCalls := 0
	ghExec = func(ctx context.Context, bin string, args ...string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		joined := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "issue view"):
			return `{"number":4,"title":"Do X","body":"body","state":"OPEN","url":"https://github.com/o/n/issues/4","labels":[],"author":{"login":"me"}}`, nil
		case strings.HasPrefix(joined, "api"): // compare ahead_by
			compareCalls++
			if compareCalls == 1 {
				return "0\n", nil // pre-code: no commits yet -> run code stage
			}
			return "1\n", nil
		case strings.HasPrefix(joined, "pr create"):
			return "https://github.com/o/n/pull/7\n", nil
		case strings.HasPrefix(joined, "pr diff"):
			return "diff --git a/x b/x\n+added\n", nil
		default:
			// pr ready, pr comment, etc.
			return "", nil
		}
	}
	t.Cleanup(func() { ghExec = orig })
}

// newTempRepo creates a git repo with one commit on main and returns its path.
func newTempRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("seed"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-m", "seed")
	return dir
}

func baseConfig(t *testing.T) PipelineConfig {
	repoDir := newTempRepo(t)
	return PipelineConfig{
		Repo:           "o/n",
		IssueNumber:    4,
		Provider:       ProviderClaude,
		RepoDir:        repoDir,
		WorktreeParent: t.TempDir(),
		RemoveWorktree: true,
		StageTimeout:   30 * time.Second,
		Timeout:        2 * time.Minute,
	}
}

func TestRunPipelineHappyPath(t *testing.T) {
	installPipelineGH(t)
	calls := installFakeAgent(t, []string{
		`{"all_met":true,"summary":"all good","acceptance_criteria":[{"criterion":"AC1","met":true,"reason":"done"}]}`,
	})

	final, err := RunPipelineSync(context.Background(), NewGH(""), baseConfig(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != "completed" {
		t.Fatalf("expected completed, got %s (err=%s)", final.Status, final.Error)
	}
	if final.Stage != "done" {
		t.Errorf("expected stage done, got %s", final.Stage)
	}
	if final.PRNumber != 7 {
		t.Errorf("expected PR #7, got %d", final.PRNumber)
	}
	if final.Review == nil || !final.Review.AllMet {
		t.Errorf("expected all_met verdict, got %+v", final.Review)
	}
	if got := strings.Join(*calls, ","); got != "plan,code,review" {
		t.Errorf("expected plan,code,review; got %q", got)
	}
	if !strings.HasPrefix(final.Branch, "agent-claude-4-") {
		t.Errorf("branch not de-Clauded: %s", final.Branch)
	}
}

func TestRunPipelineFixLoop(t *testing.T) {
	installPipelineGH(t)
	calls := installFakeAgent(t, []string{
		`{"all_met":false,"summary":"missing AC1","acceptance_criteria":[{"criterion":"AC1","met":false,"reason":"todo"}],"blocking_issues":["implement AC1"]}`,
		`{"all_met":true,"summary":"now complete","acceptance_criteria":[{"criterion":"AC1","met":true,"reason":"done"}]}`,
	})

	final, err := RunPipelineSync(context.Background(), NewGH(""), baseConfig(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != "completed" {
		t.Fatalf("expected completed, got %s (err=%s)", final.Status, final.Error)
	}
	if got := strings.Join(*calls, ","); got != "plan,code,review,fix,review" {
		t.Errorf("expected plan,code,review,fix,review; got %q", got)
	}
	if final.Iteration != 2 {
		t.Errorf("expected to finish on iteration 2, got %d", final.Iteration)
	}
}

func TestRunPipelineMaxIterationsFail(t *testing.T) {
	installPipelineGH(t)
	// Always "not met": should exhaust max_review_iterations and fail.
	installFakeAgent(t, []string{
		`{"all_met":false,"summary":"nope","acceptance_criteria":[{"criterion":"AC1","met":false,"reason":"todo"}],"blocking_issues":["do it"]}`,
	})
	cfg := baseConfig(t)
	cfg.MaxReviewIterations = 2

	final, err := RunPipelineSync(context.Background(), NewGH(""), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != "failed" {
		t.Fatalf("expected failed after max iterations, got %s", final.Status)
	}
	if !strings.Contains(final.Error, "max review iterations") {
		t.Errorf("unexpected error: %s", final.Error)
	}
}

func TestRunPipelineDetachedPersistsState(t *testing.T) {
	installPipelineGH(t)
	installFakeAgent(t, []string{
		`{"all_met":true,"summary":"ok","acceptance_criteria":[{"criterion":"AC1","met":true,"reason":"done"}]}`,
	})
	disk := NewDiskStoreAt(t.TempDir())
	cfg := baseConfig(t)
	cfg.PipelineID = "agent-pipe-4-999"

	final, err := RunPipelineDetached(context.Background(), NewGH(""), cfg, disk, 12345)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != "completed" {
		t.Fatalf("expected completed, got %s (%s)", final.Status, final.Error)
	}
	// State must be readable from disk (survives server restart).
	got, ok := disk.ReadState("agent-pipe-4-999")
	if !ok {
		t.Fatal("state not persisted to disk")
	}
	if got.Status != "completed" || got.WorkerPID != 12345 {
		t.Errorf("persisted state wrong: %+v", got)
	}
}
