package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
	"github.com/teslashibe/agent-pipeline-go/internal/stack"
)

type stackService interface {
	Submit(context.Context, stack.IssueStackSubmitRequest) (stack.IssueStackSubmitResult, error)
	Extend(context.Context, stack.IssueStackExtendRequest) (stack.IssueStackExtendResult, error)
	Status(context.Context, string) (stack.IssueStackStatusResult, error)
	Cancel(context.Context, string, string) (stack.IssueStackCancelResult, error)
	AcceptResidualRisk(context.Context, stack.IssueStackAcceptResidualRequest) (stack.IssueStackAcceptResidualResult, error)
	Reconcile(context.Context, string) (stack.IssueStackReconcileResult, error)
	FixHandoff(context.Context, stack.IssueStackFixHandoffRequest) (stack.IssueStackFixHandoffResult, error)
}

type serviceFactory func(stateDir string) stackService

type branchValidationService interface {
	Validate(context.Context, pipeline.BranchValidationRequest) (*pipeline.BranchValidationReport, error)
}

type branchValidationFactory func(stateDir string) branchValidationService

// cleanupService is the cleanup surface the CLI drives. It is an interface so
// tests can supply a fake without touching git/gh.
type cleanupService interface {
	Cleanup(context.Context, pipeline.CleanupOptions) (pipeline.CleanupResult, error)
}

// newCleanupService builds the cleanup service. It is a package var so tests can
// override it with a fake (mirroring the overridable git/gh function vars).
var newCleanupService = func() cleanupService { return pipelineCleanupService{} }

type pipelineCleanupService struct{}

func (pipelineCleanupService) Cleanup(ctx context.Context, opts pipeline.CleanupOptions) (pipeline.CleanupResult, error) {
	return pipeline.Cleanup(ctx, opts)
}

type stringList []string

type cliError struct {
	OK    bool                         `json:"ok"`
	Code  pipeline.IssueStackErrorCode `json:"code"`
	Error string                       `json:"error"`
	Hint  string                       `json:"hint,omitempty"`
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
	// No-args and help variants print the workflow-grouped overview to stdout
	// and exit 0 so a new operator can discover the happy path from --help.
	if len(args) == 0 {
		fmt.Fprint(stdout, topLevelUsage)
		return 0
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, topLevelUsage)
		return 0
	case "submit", "start":
		// "start" is an alias of "submit" to match the issue's "start or submit"
		// vocabulary while keeping the existing command working.
		return runSubmit(ctx, args[1:], stdout, stderr, newService)
	case "extend":
		return runExtend(ctx, args[1:], stdout, stderr, newService)
	case "status":
		return runStatus(ctx, args[1:], stdout, stderr, newService)
	case "recover":
		return runRecover(ctx, args[1:], stdout, stderr, newService)
	case "cancel":
		return runCancel(ctx, args[1:], stdout, stderr, newService)
	case "accept-residual":
		return runAcceptResidual(ctx, args[1:], stdout, stderr, newService)
	case "reconcile":
		return runReconcile(ctx, args[1:], stdout, stderr, newService, reconcileUsage)
	case "final-validate":
		// final-validate drives final validation, which runs inside reconcile
		// once child nodes are merged into the feature branch.
		return runReconcile(ctx, args[1:], stdout, stderr, newService, finalValidateUsage)
	case "repair-final":
		return runRepairFinal(ctx, args[1:], stdout, stderr, newService)
	case "supervise":
		return runSupervise(ctx, args[1:], stdout, stderr, newService)
	case "cleanup":
		return runCleanup(ctx, args[1:], stdout, stderr, newService)
	case "validate-branch":
		return runValidateBranch(ctx, args[1:], stdout, stderr, newValidator)
	case "preflight":
		return runPreflight(ctx, args[1:], stdout, stderr)
	default:
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, fmt.Sprintf("unknown command %q (run `agent-stack help`)", args[0]))
		return 2
	}
}

// parseSubcommandFlags parses a subcommand's flags, routing -h/--help to the
// command's usage text (stdout, exit 0) and parse errors to a structured error
// (stderr, exit 2). It returns handled=true when the caller should return the
// given exit code immediately without running the command.
func parseSubcommandFlags(fs *flag.FlagSet, args []string, usage string, stdout, stderr io.Writer) (handled bool, code int) {
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return true, 0
		}
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
		return true, 2
	}
	return false, 0
}

func runSubmit(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	var issues stringList
	var depends stringList
	repo := fs.String("repo", "", "GitHub repo as owner/name")
	baseBranch := fs.String("base-branch", "", "base branch")
	featureBranch := fs.String("feature-branch", "", "feature branch")
	epicIssue := fs.String("epic-issue", "", "optional epic issue ref included in adversarial final audit")
	provider := fs.String("provider", string(pipeline.DefaultIssueStackProvider), "provider")
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	policyFile := fs.String("policy", "", "supervisor policy YAML file")
	force := fs.Bool("force", false, "overwrite an existing non-terminal stack (discards node progress)")
	fs.Var(&issues, "issue", "issue ref; repeatable")
	fs.Var(&depends, "depends", "dependency edge dependent:dependency; repeatable")
	if handled, code := parseSubcommandFlags(fs, args, submitUsage, stdout, stderr); handled {
		return code
	}
	policy, err := pipeline.ResolveSupervisorPolicy(*policyFile)
	if err != nil {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
		return 2
	}
	result, err := newService(*stateDir).Submit(ctx, stack.IssueStackSubmitRequest{
		StackID:       *stackID,
		Repo:          *repo,
		BaseBranch:    *baseBranch,
		FeatureBranch: *featureBranch,
		EpicIssueRef:  *epicIssue,
		Issues:        []string(issues),
		Depends:       []string(depends),
		Provider:      pipeline.Provider(*provider),
		Policy:        policy,
		Force:         *force,
	})
	return writeResult(stdout, stderr, result, err)
}

func runExtend(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("extend", flag.ContinueOnError)
	var issues stringList
	var depends stringList
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	fs.Var(&issues, "issue", "issue ref; repeatable")
	fs.Var(&depends, "depends", "dependency edge dependent:dependency; repeatable")
	if handled, code := parseSubcommandFlags(fs, args, extendUsage, stdout, stderr); handled {
		return code
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	result, err := newService(*stateDir).Extend(ctx, stack.IssueStackExtendRequest{
		StackID: id,
		Issues:  []string(issues),
		Depends: []string(depends),
	})
	return writeResult(stdout, stderr, result, err)
}

func runStatus(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	if handled, code := parseSubcommandFlags(fs, args, statusUsage, stdout, stderr); handled {
		return code
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	result, err := newService(*stateDir).Status(ctx, id)
	return writeResult(stdout, stderr, result, err)
}

func runCancel(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("cancel", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	reason := fs.String("reason", "cancelled from CLI", "cancel reason")
	if handled, code := parseSubcommandFlags(fs, args, cancelUsage, stdout, stderr); handled {
		return code
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	result, err := newService(*stateDir).Cancel(ctx, id, *reason)
	return writeResult(stdout, stderr, result, err)
}

func runAcceptResidual(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("accept-residual", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	findingID := fs.String("finding-id", "", "final validation finding ID")
	actor := fs.String("actor", "", "actor accepting the residual risk")
	reason := fs.String("reason", "", "acceptance reason")
	if handled, code := parseSubcommandFlags(fs, args, acceptResidualUsage, stdout, stderr); handled {
		return code
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	result, err := newService(*stateDir).AcceptResidualRisk(ctx, stack.IssueStackAcceptResidualRequest{
		StackID:   id,
		FindingID: *findingID,
		Actor:     *actor,
		Reason:    *reason,
	})
	return writeResult(stdout, stderr, result, err)
}

func runReconcile(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory, usage string) int {
	fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	if handled, code := parseSubcommandFlags(fs, args, usage, stdout, stderr); handled {
		return code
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
	effort := fs.String("effort", "", "validation reasoning effort")
	hostVerificationPath := fs.String("host-verification", "", "JSON file defining explicit host verification commands")
	stateDir := fs.String("state-dir", "", "branch validation report directory")
	stageTimeoutMinutes := fs.Int("stage-timeout-minutes", 0, "validation stage timeout in minutes")
	fs.Var(&issues, "issue", "issue ref owner/repo#number or number; repeatable")
	fs.Var(&focus, "focus", "validation focus area; repeatable")
	fs.Var(&commands, "command", "validation command to run; repeatable")
	if handled, code := parseSubcommandFlags(fs, args, validateBranchUsage, stdout, stderr); handled {
		return code
	}
	var hostVerification *pipeline.HostVerificationConfig
	if path := strings.TrimSpace(*hostVerificationPath); path != "" {
		loaded, err := loadHostVerificationConfig(path)
		if err != nil {
			writeError(stderr, pipeline.IssueStackErrorValidationFailed, err.Error())
			return 2
		}
		hostVerification = loaded
	}
	req := pipeline.BranchValidationRequest{
		RepoDir:          *repoDir,
		Repo:             *repo,
		FeatureRef:       *featureBranch,
		BaseRef:          *baseBranch,
		Issues:           []string(issues),
		FocusAreas:       []string(focus),
		Commands:         []string(commands),
		HostVerification: hostVerification,
		Provider:         pipeline.Provider(*provider),
		Model:            *model,
		Effort:           *effort,
		StateDir:         *stateDir,
	}
	if *stageTimeoutMinutes > 0 {
		req.StageTimeout = time.Duration(*stageTimeoutMinutes) * time.Minute
	}
	report, err := newValidator(*stateDir).Validate(ctx, req)
	if err != nil {
		return writeResult(stdout, stderr, report, err)
	}
	data, err := pipeline.FormatBranchValidationReport(report)
	if err != nil {
		writeError(stderr, pipeline.IssueStackErrorInternal, err.Error())
		return 1
	}
	_, _ = stdout.Write(data)
	if report != nil && report.Verdict == pipeline.BranchValidationFail {
		return 1
	}
	return 0
}

func loadHostVerificationConfig(path string) (*pipeline.HostVerificationConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("host verification config: read %q: %w", path, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var config pipeline.HostVerificationConfig
	if err := decoder.Decode(&config); err != nil {
		return nil, fmt.Errorf("host verification config: parse %q: %w", path, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("host verification config: parse %q: multiple JSON values", path)
		}
		return nil, fmt.Errorf("host verification config: parse %q: trailing content: %w", path, err)
	}
	if _, err := pipeline.NormalizeHostVerificationConfig(config); err != nil {
		return nil, fmt.Errorf("host verification config: validate %q: %w", path, err)
	}
	return &config, nil
}

func defaultBranchValidationFactory(stateDir string) branchValidationService {
	return pipeline.BranchValidationService{
		GitHub: pipeline.NewGH(""),
		Store:  pipeline.NewBranchValidationDiskStoreAt(stateDir),
	}
}

func defaultServiceFactory(stateDir string) stackService {
	svc := stack.IssueStackService{Store: pipeline.NewIssueStackDiskStoreAt(stateDir)}
	// AGENT_STACK_TIMEOUT_SECONDS overrides the default per-call bound (5s),
	// which is too tight when a single reconcile tick merges a PR and starts
	// several child workers (git/gh ops can exceed 5s). Opt-in; unset keeps
	// the default behavior.
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_TIMEOUT_SECONDS")); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
			svc.Timeout = time.Duration(secs) * time.Second
		}
	}
	// AGENT_STACK_STAGE_TIMEOUT_SECONDS bounds provider stages; unset falls back
	// to DefaultIssueStackStageTimeout.
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_STAGE_TIMEOUT_SECONDS")); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
			svc.StageTimeout = time.Duration(secs) * time.Second
		}
	}
	// AGENT_STACK_FINAL_REVIEW_TIMEOUT_SECONDS bounds the final-validation review
	// as its own class (default >= 30m). It must never be sized to a reconcile
	// tick or the review is SIGKILLed mid-run (#172).
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_FINAL_REVIEW_TIMEOUT_SECONDS")); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
			svc.FinalReviewTimeout = time.Duration(secs) * time.Second
		}
	}
	// AGENT_STACK_WORKER_START_TIMEOUT_SECONDS bounds a single worker-start launch
	// as its own class, detached from the short reconcile tick so worktree creation
	// on a large repo is not killed by the tick deadline (#205).
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_WORKER_START_TIMEOUT_SECONDS")); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
			svc.WorkerStartTimeout = time.Duration(secs) * time.Second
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
	_ = enc.Encode(cliError{OK: false, Code: code, Error: message, Hint: pipeline.IssueStackErrorHint(code, message)})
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
