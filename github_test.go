package pipeline

import (
	"context"
	"testing"
)

func TestPRNumberFromURL(t *testing.T) {
	t.Parallel()
	n, err := prNumberFromURL(context.Background(), NewGH("gh"), "teslashibe/agent-pipeline-go", "https://github.com/teslashibe/agent-pipeline-go/pull/123")
	if err != nil {
		t.Fatalf("prNumberFromURL: %v", err)
	}
	if n != 123 {
		t.Fatalf("n = %d, want 123", n)
	}
}
