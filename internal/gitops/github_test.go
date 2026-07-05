package gitops

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDeleteRemoteBranch(t *testing.T) {
	t.Run("requires repo and branch", func(t *testing.T) {
		if err := NewGH("gh").DeleteRemoteBranch(context.Background(), "", "b"); err == nil {
			t.Fatal("expected error for empty repo")
		}
	})

	t.Run("issues DELETE on the ref", func(t *testing.T) {
		var got []string
		orig := GHRun
		GHRun = func(_ context.Context, _ string, args ...string) (string, error) {
			got = args
			return "", nil
		}
		defer func() { GHRun = orig }()
		if err := NewGH("gh").DeleteRemoteBranch(context.Background(), "owner/name", "agent-claude-1-2"); err != nil {
			t.Fatalf("DeleteRemoteBranch: %v", err)
		}
		want := []string{"api", "-X", "DELETE", "repos/owner/name/git/refs/heads/agent-claude-1-2"}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("args = %v, want %v", got, want)
		}
	})

	t.Run("missing ref is idempotent success", func(t *testing.T) {
		orig := GHRun
		GHRun = func(_ context.Context, _ string, _ ...string) (string, error) {
			return "Reference does not exist", errors.New("exit 1")
		}
		defer func() { GHRun = orig }()
		if err := NewGH("gh").DeleteRemoteBranch(context.Background(), "owner/name", "gone"); err != nil {
			t.Fatalf("expected nil for missing ref, got %v", err)
		}
	})
}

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

func TestParseBranchCompare(t *testing.T) {
	t.Parallel()
	compare, err := parseBranchCompare(`{
		"status":"ahead",
		"ahead_by":2,
		"behind_by":1,
		"base_commit":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		"head_commit":{"sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		"merge_base_commit":{"sha":"cccccccccccccccccccccccccccccccccccccccc"}
	}`)
	if err != nil {
		t.Fatalf("parseBranchCompare: %v", err)
	}
	if compare.AheadBy != 2 || compare.BehindBy != 1 || compare.Status != "ahead" {
		t.Fatalf("compare = %#v", compare)
	}
	if compare.BaseHeadSHA == "" || compare.HeadSHA == "" || compare.MergeBaseSHA == "" {
		t.Fatalf("compare SHAs = %#v, want populated", compare)
	}
}

func TestCompareRefsPathEscapesSlashedBranchNames(t *testing.T) {
	t.Parallel()
	got := compareRefsPath("feat/multi-provider-pipeline", "agent-codex-34-1782102131")
	want := "feat%2Fmulti-provider-pipeline...agent-codex-34-1782102131"
	if got != want {
		t.Fatalf("compareRefsPath = %q, want %q", got, want)
	}
}
