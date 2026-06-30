package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// PreflightHookResult is the result of a wired-in preflight integration. The
// hook owns the checks that need network or a checkout (gh auth, clean repo,
// branch-not-checked-out-elsewhere). Messages are surfaced verbatim.
type PreflightHookResult struct {
	OK       bool
	Messages []string
}

// preflightHook is the integration point for landed/forthcoming preflight work
// (issue #116 leaves this seam per its acceptance criteria). When nil, the
// command prints a clearly-marked "integration pending" manual checklist
// instead of implying the deeper checks passed.
var preflightHook func(ctx context.Context, repoDir, stateDir string) (PreflightHookResult, error)

// runPreflight checks the environment before a stack run. It asserts the checks
// it can verify cheaply and offline, then defers the network/checkout checks to
// preflightHook if wired, or prints a manual checklist otherwise.
func runPreflight(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "stack state directory")
	repoDir := fs.String("repo-dir", "", "local checkout for AGENT_REPO_DIR")
	if handled, code := parseSubcommandFlags(fs, args, preflightUsage, stdout, stderr); handled {
		return code
	}
	repo := firstNonEmpty(*repoDir, os.Getenv("AGENT_REPO_DIR"))
	state := firstNonEmpty(*stateDir, os.Getenv("AGENT_STATE_DIR"))

	var b strings.Builder
	b.WriteString("agent-stack preflight — environment checks\n\n")

	ok := true
	check := func(name string, pass bool, detail string) {
		mark := "FAIL"
		if pass {
			mark = "ok"
		} else {
			ok = false
		}
		fmt.Fprintf(&b, "  [%s] %s", mark, name)
		if strings.TrimSpace(detail) != "" {
			fmt.Fprintf(&b, " — %s", detail)
		}
		b.WriteString("\n")
	}

	check("AGENT_REPO_DIR set", strings.TrimSpace(repo) != "", "clean checkout the pipeline operates on")
	check("AGENT_STATE_DIR set", strings.TrimSpace(state) != "", "state directory outside the repo")
	check("AGENT_WORKTREE_PARENT set", strings.TrimSpace(os.Getenv("AGENT_WORKTREE_PARENT")) != "", "worktree parent outside the repo")
	check("AGENT_WORKER_BIN set", strings.TrimSpace(os.Getenv("AGENT_WORKER_BIN")) != "", "path to built agent-mcp-worker")

	if repo != "" && state != "" {
		check("AGENT_STATE_DIR outside AGENT_REPO_DIR", !pathWithin(state, repo),
			"state inside the repo dirties the checkout and blocks clean-worktree checks")
	}

	b.WriteString("\n")
	if preflightHook != nil {
		res, err := preflightHook(ctx, repo, state)
		if err != nil {
			ok = false
			fmt.Fprintf(&b, "  [FAIL] preflight integration — %v\n", err)
		} else {
			for _, msg := range res.Messages {
				b.WriteString("  " + msg + "\n")
			}
			if !res.OK {
				ok = false
			}
		}
	} else {
		b.WriteString("Preflight integration pending — run these manual checks (see runbook Prerequisites):\n")
		b.WriteString("  - gh auth status                      (GitHub auth)\n")
		b.WriteString("  - authenticate the selected provider CLI\n")
		b.WriteString("  - git -C \"$AGENT_REPO_DIR\" status --short   (repo is clean)\n")
		b.WriteString("  - git -C \"$AGENT_REPO_DIR\" worktree list    (feature branch not checked out elsewhere)\n")
	}

	b.WriteString("\n")
	if ok {
		b.WriteString("Asserted checks passed. Complete any manual checks above before submitting.\n")
	} else {
		b.WriteString("One or more checks failed — resolve them before submitting a stack.\n")
	}
	fmt.Fprint(stdout, b.String())
	if !ok {
		return 1
	}
	return 0
}

// pathWithin reports whether child is the same as or nested under parent.
func pathWithin(child, parent string) bool {
	c, err := filepath.Abs(strings.TrimSpace(child))
	if err != nil {
		return false
	}
	p, err := filepath.Abs(strings.TrimSpace(parent))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(p, c)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}
