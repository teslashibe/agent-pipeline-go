package pipeline

import (
	"os"
	"strings"
	"testing"
)

// slackModulePath is the deferred Slack production surface. Only
// cmd/agent-slack-server may import it; the core library and the primary
// CLI/worker binaries must not, so the deferred Slack surface stays a removable
// adapter and its blast radius on core changes is zero (see docs/specs and
// docs/cli-first-architecture.md).
const slackModulePath = "github.com/teslashibe/agent-pipeline-go/internal/slack"

// TestSlackBoundary enforces that the deferred Slack package stays isolated: no
// core pipeline source file imports internal/slack, so the core builds and its
// tests pass without the Slack package.
//
// The scan is tag-agnostic: it parses imports of every root .go source
// (regardless of build tags) so a build-tagged file cannot smuggle in a
// dependency the normal build would hide.
func TestSlackBoundary(t *testing.T) {
	t.Parallel()

	offenders := map[string][]string{}

	rootEntries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read core library dir: %v", err)
	}
	for _, e := range rootEntries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		for _, imp := range fileImports(t, e.Name()) {
			if imp == slackModulePath || strings.HasPrefix(imp, slackModulePath+"/") {
				offenders[e.Name()] = append(offenders[e.Name()], imp)
			}
		}
	}

	for path, imps := range offenders {
		t.Errorf("%s imports deferred Slack module %v; the core library must not depend on internal/slack (keep it isolated behind cmd/agent-slack-server). See docs/cli-first-architecture.md.", path, imps)
	}
}
