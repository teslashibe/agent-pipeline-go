package pipeline

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// runFinalGitOutput runs a git command in dir and returns its combined output.
// It is a thin exec wrapper shared by the core branch validator and the
// extracted internal/stack final-validation flow (via the RunFinalGitOutput
// bridge), so both read git state through one helper.
func runFinalGitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
