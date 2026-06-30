package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

type stackService interface {
	Submit(context.Context, pipeline.IssueStackSubmitRequest) (pipeline.IssueStackSubmitResult, error)
	Status(context.Context, string) (pipeline.IssueStackStatusResult, error)
	Cancel(context.Context, string, string) (pipeline.IssueStackCancelResult, error)
	AcceptResidualRisk(context.Context, pipeline.IssueStackAcceptResidualRequest) (pipeline.IssueStackAcceptResidualResult, error)
	Reconcile(context.Context, string) (pipeline.IssueStackReconcileResult, error)
}

type serviceFactory func(stateDir string) stackService

type branchValidationService interface {
	Validate(context.Context, pipeline.BranchValidationRequest) (*pipeline.BranchValidationReport, error)
}

type branchValidationFactory func(stateDir string) branchValidationService

type stringList []string

type cliError struct {
	OK    bool                         `json:"ok"`
	Code  pipeline.IssueStackErrorCode `json:"code"`
	Error string                       `json:"error"`
}

func (l *stringList) String() string {
	return strings.Join(*l, ",")
}

func (l *stringList) Set(value string) error {
	*l = append(*l, value)
	return nil
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, defaultServiceFactory, defaultBranchValidationFactory))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory, newValidator branchValidationFactory) int {
	if len(args) == 0 {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, "command is required")
		return 2
	}
	switch args[0] {
	case "submit":
		return runSubmit(ctx, args[1:], stdout, stderr, newService)
	case "status":
		return runStatus(ctx, args[1:], stdout, stderr, newService)
	case "cancel":
		return runCancel(ctx, args[1:], stdout, stderr, newService)
	case "accept-residual":
		return runAcceptResidual(ctx, args[1:], stdout, stderr, newService)
	case "reconcile":
		return runReconcile(ctx, args[1:], stdout, stderr, newService)
	case "validate-branch":
		return runValidateBranch(ctx, args[1:], stdout, stderr, newValidator)
	case "preflight":
		return runPreflight(ctx, args[1:], stdout, stderr)
	default:
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, fmt.Sprintf("unknown command %q", args[0]))
		return 2
	}
}

func runSubmit(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var issues stringList
	var depends stringList
	repo := fs.String("repo", "", "GitHub repo as owner/name")
	baseBranch := fs.String("base-branch", "", "base branch")
	featureBranch := fs.String("feature-branch", "", "feature branch")
	provider := fs.String("provider", string(pipeline.DefaultIssueStackProvider), "provider")
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	fs.Var(&issues, "issue", "issue ref; repeatable")
	fs.Var(&depends, "depends", "dependency edge dependent:dependency; repeatable")
	if err := fs.Parse(args); err != nil {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
		return 2
	}
	result, err := newService(*stateDir).Submit(ctx, pipeline.IssueStackSubmitRequest{
		StackID:       *stackID,
		Repo:          *repo,
		BaseBranch:    *baseBranch,
		FeatureBranch: *featureBranch,
		Issues:        []string(issues),
		Depends:       []string(depends),
		Provider:      pipeline.Provider(*provider),
	})
	return writeResult(stdout, stderr, result, err)
}

func runStatus(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	if err := fs.Parse(args); err != nil {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
		return 2
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	result, err := newService(*stateDir).Status(ctx, id)
	return writeResult(stdout, stderr, result, err)
}

func runCancel(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("cancel", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	reason := fs.String("reason", "cancelled from CLI", "cancel reason")
	if err := fs.Parse(args); err != nil {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
		return 2
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	result, err := newService(*stateDir).Cancel(ctx, id, *reason)
	return writeResult(stdout, stderr, result, err)
}

func runAcceptResidual(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("accept-residual", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	findingID := fs.String("finding-id", "", "final validation finding ID")
	actor := fs.String("actor", "", "actor accepting the residual risk")
	reason := fs.String("reason", "", "acceptance reason")
	if err := fs.Parse(args); err != nil {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
		return 2
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	result, err := newService(*stateDir).AcceptResidualRisk(ctx, pipeline.IssueStackAcceptResidualRequest{
		StackID:   id,
		FindingID: *findingID,
		Actor:     *actor,
		Reason:    *reason,
	})
	return writeResult(stdout, stderr, result, err)
}

func runReconcile(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	if err := fs.Parse(args); err != nil {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
		return 2
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	result, err := newService(*stateDir).Reconcile(ctx, id)
	return writeResult(stdout, stderr, result, err)
}

func runValidateBranch(ctx context.Context, args []string, stdout, stderr io.Writer, newValidator branchValidationFactory) int {
	fs := flag.NewFlagSet("validate-branch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var issues stringList
	var focus stringList
	var commands stringList
	repo := fs.String("repo", "", "GitHub repo as owner/name")
	repoDir := fs.String("repo-dir", "", "local repo checkout to validate")
	featureBranch := fs.String("feature-branch", "", "feature branch/ref to validate")
	baseBranch := fs.String("base-branch", "", "base branch/ref for comparison")
	provider := fs.String("provider", "", "provider")
	model := fs.String("model", "", "validation model alias")
	stateDir := fs.String("state-dir", "", "branch validation report directory")
	stageTimeoutMinutes := fs.Int("stage-timeout-minutes", 0, "validation stage timeout in minutes")
	fs.Var(&issues, "issue", "issue ref owner/repo#number or number; repeatable")
	fs.Var(&focus, "focus", "validation focus area; repeatable")
	fs.Var(&commands, "command", "validation command to run; repeatable")
	if err := fs.Parse(args); err != nil {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
		return 2
	}
	req := pipeline.BranchValidationRequest{
		RepoDir:    *repoDir,
		Repo:       *repo,
		FeatureRef: *featureBranch,
		BaseRef:    *baseBranch,
		Issues:     []string(issues),
		FocusAreas: []string(focus),
		Commands:   []string(commands),
		Provider:   pipeline.Provider(*provider),
		Model:      *model,
		StateDir:   *stateDir,
	}
	if *stageTimeoutMinutes > 0 {
		req.StageTimeout = time.Duration(*stageTimeoutMinutes) * time.Minute
	}
	report, err := newValidator(*stateDir).Validate(ctx, req)
	return writeResult(stdout, stderr, report, err)
}

func defaultBranchValidationFactory(stateDir string) branchValidationService {
	return pipeline.BranchValidationService{
		GitHub: pipeline.NewGH(""),
		Store:  pipeline.NewBranchValidationDiskStoreAt(stateDir),
	}
}

// preflightRunner runs preflight checks. It is overridable so tests can assert
// flag/env parsing and report rendering without shelling out to git/gh.
var preflightRunner = pipeline.RunPreflight

func runPreflight(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo := fs.String("repo", "", "GitHub repo as owner/name")
	baseBranch := fs.String("base-branch", "main", "base branch")
	featureBranch := fs.String("feature-branch", "", "feature branch")
	provider := fs.String("provider", string(pipeline.DefaultIssueStackProvider), "provider")
	repoDir := fs.String("repo-dir", "", "local repo checkout (defaults to AGENT_REPO_DIR)")
	stateDir := fs.String("state-dir", "", "stack state directory (defaults to AGENT_STATE_DIR)")
	worktreeParent := fs.String("worktree-parent", "", "worktree parent dir (defaults to AGENT_WORKTREE_PARENT)")
	allowDirty := fs.Bool("allow-dirty", false, "allow a dirty repo checkout")
	checkProvider := fs.Bool("check-provider", false, "run a provider binary/auth smoke check")
	if err := fs.Parse(args); err != nil {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
		return 2
	}
	req := pipeline.PreflightRequest{
		Repo:           strings.TrimSpace(*repo),
		BaseBranch:     strings.TrimSpace(*baseBranch),
		FeatureBranch:  strings.TrimSpace(*featureBranch),
		Provider:       pipeline.Provider(*provider),
		RepoDir:        firstNonEmpty(*repoDir, os.Getenv("AGENT_REPO_DIR")),
		StateDir:       firstNonEmpty(*stateDir, os.Getenv("AGENT_STATE_DIR")),
		WorktreeParent: firstNonEmpty(*worktreeParent, os.Getenv("AGENT_WORKTREE_PARENT")),
		AllowDirty:     *allowDirty,
		CheckProvider:  *checkProvider,
	}
	report := preflightRunner(ctx, req)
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

func defaultServiceFactory(stateDir string) stackService {
	svc := pipeline.IssueStackService{Store: pipeline.NewIssueStackDiskStoreAt(stateDir)}
	// AGENT_STACK_TIMEOUT_SECONDS overrides the default per-call bound (5s),
	// which is too tight when a single reconcile tick merges a PR and starts
	// several child workers (git/gh ops can exceed 5s). Opt-in; unset keeps
	// the default behavior.
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_TIMEOUT_SECONDS")); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
			svc.Timeout = time.Duration(secs) * time.Second
		}
	}
	return svc
}

func writeResult(stdout, stderr io.Writer, result any, err error) int {
	if err != nil {
		code := pipeline.IssueStackErrorCodeFor(err)
		if code == "" {
			code = pipeline.IssueStackErrorInternal
		}
		writeError(stderr, code, err.Error())
		if code == pipeline.IssueStackErrorValidationFailed {
			return 2
		}
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(result); err != nil {
		writeError(stderr, pipeline.IssueStackErrorInternal, err.Error())
		return 1
	}
	return 0
}

func writeError(w io.Writer, code pipeline.IssueStackErrorCode, message string) {
	if code == "" {
		code = pipeline.IssueStackErrorInternal
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(cliError{OK: false, Code: code, Error: message})
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
