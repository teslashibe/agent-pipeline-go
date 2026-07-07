package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"
	"strings"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

// runPreflight executes the real reusable preflight engine and returns its
// structured report. The command mirrors the documented CLI flags and falls back
// to AGENT_* env vars so Cursor skills, scripts, and local operators all drive
// the same checks.
func runPreflight(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	repo := fs.String("repo", "", "GitHub repo as owner/name")
	baseBranch := fs.String("base-branch", "main", "base branch")
	featureBranch := fs.String("feature-branch", "", "feature branch")
	provider := fs.String("provider", string(pipeline.DefaultIssueStackProvider), "provider")
	repoDir := fs.String("repo-dir", "", "local repo checkout (defaults to AGENT_REPO_DIR)")
	stateDir := fs.String("state-dir", "", "stack state directory (defaults to AGENT_STATE_DIR)")
	worktreeParent := fs.String("worktree-parent", "", "worktree parent dir (defaults to AGENT_WORKTREE_PARENT)")
	policyFile := fs.String("policy", "", "supervisor policy YAML file")
	allowDirty := fs.Bool("allow-dirty", false, "allow a dirty repo checkout")
	checkProvider := fs.Bool("check-provider", false, "run a provider binary/auth smoke check")
	if handled, code := parseSubcommandFlags(fs, args, preflightUsage, stdout, stderr); handled {
		return code
	}
	policy, err := pipeline.ResolveSupervisorPolicy(*policyFile)
	if err != nil {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
		return 2
	}
	req := pipeline.PreflightRequest{
		Repo:                      strings.TrimSpace(*repo),
		BaseBranch:                strings.TrimSpace(*baseBranch),
		FeatureBranch:             strings.TrimSpace(*featureBranch),
		Provider:                  pipeline.Provider(*provider),
		RepoDir:                   firstNonEmpty(*repoDir, os.Getenv("AGENT_REPO_DIR")),
		StateDir:                  firstNonEmpty(*stateDir, os.Getenv("AGENT_STATE_DIR")),
		WorktreeParent:            firstNonEmpty(*worktreeParent, os.Getenv("AGENT_WORKTREE_PARENT")),
		AllowDirty:                *allowDirty,
		CheckProvider:             *checkProvider,
		Policy:                    policy,
		AutoCommitProviderChanges: strings.EqualFold(strings.TrimSpace(os.Getenv("AGENT_AUTO_COMMIT_PROVIDER_CHANGES")), "true"),
	}
	report := pipeline.RunPreflight(ctx, req)
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		writeError(stderr, pipeline.IssueStackErrorInternal, err.Error())
		return 1
	}
	if !report.OK {
		return 1
	}
	return 0
}
