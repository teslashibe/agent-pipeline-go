package pipeline

import (
	"os"
	"strings"
	"testing"
)

// stackModulePath is the extracted issue-stack DAG orchestration surface. Only
// cmd/agent-stack (and the stack package's own tests) may import it; the core
// library must not, so the stack layer stays a compiler-enforced seam over the
// single-issue pipeline core and the core builds without it (see
// docs/specs/issue-stack.md and docs/cli-first-architecture.md).
const stackModulePath = "github.com/teslashibe/agent-pipeline-go/internal/stack"

// TestStackBoundary enforces the one-way dependency stack -> pipeline core: no
// core pipeline source file imports internal/stack, so the core builds and its
// tests pass without the stack package.
//
// The scan is tag-agnostic: it parses imports of every root .go source
// (regardless of build tags) so a build-tagged file cannot smuggle in a
// dependency the normal build would hide.
func TestStackBoundary(t *testing.T) {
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
			if imp == stackModulePath || strings.HasPrefix(imp, stackModulePath+"/") {
				offenders[e.Name()] = append(offenders[e.Name()], imp)
			}
		}
	}

	for path, imps := range offenders {
		t.Errorf("%s imports the stack module %v; the core library must not depend on internal/stack (the dependency is one-way: internal/stack -> pipeline core). See docs/specs/issue-stack.md.", path, imps)
	}
}
