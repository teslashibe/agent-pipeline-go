package pipeline

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCommandSourcesPresent(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"mcp_boundary_test.go",
		"slack_boundary_test.go",
		"dashboard_boundary_test.go",
		"cmd/agent-mcp/main.go",
		"cmd/agent-mcp/detached_darwin.go",
		"cmd/agent-mcp-worker/main.go",
		"cmd/agent-slack-server/main.go",
		"cmd/agent-dashboard/main.go",
		"cmd/agent-dashboard/static/index.html",
		"cmd/agent-dashboard/static/styles.css",
		"cmd/agent-dashboard/static/app.js",
	} {
		path := path
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			info, err := os.Stat(filepath.FromSlash(path))
			if err != nil {
				t.Fatalf("required command source missing: %v", err)
			}
			if info.IsDir() {
				t.Fatalf("required command source is a directory: %s", path)
			}
		})
	}
}
