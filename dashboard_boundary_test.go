package pipeline

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dashboardCmdPath is the optional read-only dashboard binary. The dashboard's
// render logic lives in the core `pipeline` package (dashboard.go) by design;
// the removable surface is the HTTP-serving main package under
// cmd/agent-dashboard. The core library and the primary CLI/worker binaries must
// not import it, so the dashboard stays a removable adapter that can be absent
// without affecting the pipeline/stack state machines (see
// docs/cli-first-architecture.md).
const dashboardCmdPath = "github.com/teslashibe/agent-pipeline-go/cmd/agent-dashboard"

// TestDashboardBoundary enforces that the optional dashboard binary stays
// isolated: the core pipeline package and the primary CLI/worker binaries never
// import cmd/agent-dashboard, so removing the dashboard cannot break the primary
// build/test path. The dependency is strictly one-way — cmd/agent-dashboard
// imports the core pipeline package, never the reverse.
//
// The scan is tag-agnostic: it parses imports of every .go source (regardless of
// build tags or target platform) so a build-tagged file cannot smuggle in a
// dependency the normal build would hide. This mirrors TestMCPBoundary and
// TestSlackBoundary.
func TestDashboardBoundary(t *testing.T) {
	t.Parallel()

	offenders := map[string][]string{}

	check := func(path string) {
		for _, imp := range fileImports(t, path) {
			if imp == dashboardCmdPath || strings.HasPrefix(imp, dashboardCmdPath+"/") {
				offenders[path] = append(offenders[path], imp)
			}
		}
	}

	// Core library: the repo-root .go files (package pipeline). The cmd/ tree is
	// scanned explicitly below, never as part of the core library.
	rootEntries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read core library dir: %v", err)
	}
	for _, e := range rootEntries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		check(e.Name())
	}

	// Primary binaries: recurse each command directory.
	for _, dir := range []string{"cmd/agent-stack", "cmd/agent-mcp-worker"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasSuffix(path, ".go") {
				check(path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}

	for path, imps := range offenders {
		t.Errorf("%s imports optional dashboard binary %v; the core library and primary CLI/worker must not depend on cmd/agent-dashboard (keep it a removable adapter). See docs/cli-first-architecture.md.", path, imps)
	}
}
