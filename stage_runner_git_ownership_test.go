package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

func TestStageRunnerPassesGitOwnershipToCodeAndFixPrompts(t *testing.T) {
	for _, hostOwned := range []bool{false, true} {
		t.Run(fmt.Sprintf("host_owned_%t", hostOwned), func(t *testing.T) {
			var invocations []struct {
				stage  string
				cfg    PipelineConfig
				prompt string
			}

			originalProvider := RunProviderStageFunc
			originalGit := gitops.GitRun
			originalGH := gitops.GHRun
			t.Cleanup(func() {
				RunProviderStageFunc = originalProvider
				gitops.GitRun = originalGit
				gitops.GHRun = originalGH
			})

			RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, stage, _, prompt string) (*StageResult, error) {
				invocations = append(invocations, struct {
					stage  string
					cfg    PipelineConfig
					prompt string
				}{stage: stage, cfg: cfg, prompt: prompt})
				switch stage {
				case "code":
					return &StageResult{Result: "code complete"}, nil
				case "review":
					raw := `{"all_met":false,"summary":"needs a fix","acceptance_criteria":[],"blocking_issues":["fix me"],"blocking_issue_assessments":[],"suggestions":[]}`
					return &StageResult{Result: raw, Output: raw}, nil
				case "fix":
					return nil, errors.New("stop after fix prompt capture")
				default:
					return nil, fmt.Errorf("unexpected stage %q", stage)
				}
			}

			gitops.GitRun = func(_ context.Context, _ string, args ...string) (string, error) {
				if len(args) >= 2 && args[0] == "status" && args[1] == "--short" {
					return "", nil
				}
				if len(args) >= 3 && args[0] == "rev-parse" {
					if args[len(args)-1] == "refs/remotes/origin/main" {
						return "base\n", nil
					}
					return "head\n", nil
				}
				return "", nil
			}
			gitops.GHRun = func(_ context.Context, _ string, args ...string) (string, error) {
				if len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/compare/") {
					return `{"ahead_by":1,"behind_by":0,"status":"ahead","base_commit":{"sha":"base"},"head_commit":{"sha":"head"},"merge_base_commit":{"sha":"base"}}`, nil
				}
				if len(args) >= 2 && args[0] == "pr" && args[1] == "create" {
					return "https://github.com/owner/repo/pull/101\n", nil
				}
				if len(args) >= 2 && args[0] == "pr" && args[1] == "diff" {
					return "diff\n", nil
				}
				if len(args) >= 2 && args[0] == "pr" && (args[1] == "comment" || args[1] == "ready") {
					return "", nil
				}
				return "", fmt.Errorf("unexpected fake gh args: %v", args)
			}

			worktree := t.TempDir()
			state := &PipelineState{
				ID:             "prompt-ownership",
				Repo:           "owner/repo",
				Issue:          271,
				Status:         PipelineStatusRunning,
				Stage:          "code",
				WorktreePath:   worktree,
				Branch:         "agent-codex-271-1",
				IssueSnapshot:  &Issue{Number: 271, Title: "Git handoff", Body: "body"},
				Plan:           "plan",
				RegenerateCode: true,
			}
			cfg := PipelineConfig{
				Provider:                  ProviderCodex,
				Repo:                      state.Repo,
				IssueNumber:               state.Issue,
				BaseBranch:                "main",
				RepoDir:                   worktree,
				PlanningMode:              PlanningModeSkip,
				MaxReviewIterations:       2,
				AutoCommitProviderChanges: hostOwned,
			}
			store := NewPipelineStore()
			store.Add(state.ID, state, nil)
			runPipelineAsync(context.Background(), NewGH("fake-gh"), cfg, state, store, nil)

			for _, stage := range []string{"code", "fix"} {
				var found *struct {
					stage  string
					cfg    PipelineConfig
					prompt string
				}
				for i := range invocations {
					if invocations[i].stage == stage {
						found = &invocations[i]
						break
					}
				}
				if found == nil {
					t.Fatalf("missing %s invocation; got stages %#v", stage, invocations)
				}
				if found.cfg.AutoCommitProviderChanges != hostOwned {
					t.Fatalf("%s cfg.AutoCommitProviderChanges=%t, want %t", stage, found.cfg.AutoCommitProviderChanges, hostOwned)
				}
				if hostOwned {
					if !strings.Contains(found.prompt, "Host automation owns Git metadata") || strings.Contains(found.prompt, "You MUST commit") || strings.Contains(found.prompt, "You MUST push") {
						t.Fatalf("%s prompt did not use host-owned handoff:\n%s", stage, found.prompt)
					}
				} else if !strings.Contains(found.prompt, "You MUST commit") || !strings.Contains(found.prompt, "You MUST push") {
					t.Fatalf("%s prompt did not use worker-owned handoff:\n%s", stage, found.prompt)
				}
			}
		})
	}
}
