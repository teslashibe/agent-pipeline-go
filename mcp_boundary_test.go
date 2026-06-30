package pipeline

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mcpModulePath is the optional MCP adapter dependency. Only cmd/agent-mcp may
// import it; the core library and the primary CLI/worker binaries must not, so
// MCP stays a removable adapter (see docs/mcp-audit.md and
// docs/cli-first-architecture.md).
const mcpModulePath = "github.com/mark3labs/mcp-go"

// TestMCPBoundary enforces that the optional MCP server stays isolated: the core
// pipeline package and the primary CLI/worker binaries never import mcp-go, so
// removing cmd/agent-mcp cannot break the primary build/test path.
//
// The scan is tag-agnostic: it parses imports of every .go source (regardless
// of build tags or target platform) so a build-tagged file cannot smuggle in a
// dependency the normal build would hide.
func TestMCPBoundary(t *testing.T) {
	t.Parallel()

	offenders := map[string][]string{}

	check := func(path string) {
		for _, imp := range fileImports(t, path) {
			if imp == mcpModulePath || strings.HasPrefix(imp, mcpModulePath+"/") {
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
		t.Errorf("%s imports optional MCP module %v; the core library and primary CLI/worker must not depend on mcp-go (keep it isolated in cmd/agent-mcp). See docs/mcp-audit.md.", path, imps)
	}
}

func fileImports(t *testing.T, path string) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	out := make([]string, 0, len(file.Imports))
	for _, spec := range file.Imports {
		out = append(out, strings.Trim(spec.Path.Value, `"`))
	}
	return out
}
