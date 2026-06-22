package pipeline

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBuildIntakeRequest(t *testing.T) {
	t.Parallel()

	updatedAt := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	workspace := &Workspace{
		ID:              "verum",
		PrimaryRepo:     "teslashibe/verum",
		DependencyRepos: []string{"teslashibe/shared-packages", "teslashibe/agent-pipeline-go"},
	}

	req, ok, err := BuildIntakeRequest(IntakeBuildInput{
		Repo:         "teslashibe/verum",
		EventVersion: "v4",
		Issue: Issue{
			Number:  123,
			Title:   "Checkout fails after renewal",
			HTMLURL: "https://github.com/teslashibe/verum/issues/123",
			Labels:  []string{"app:verum", "agent:intake-ready"},
			Author:  "octo",
		},
		Enrichment: IntakeEnrichment{
			Status:    "complete",
			Summary:   "Cursor/cloud context summary from the issue body",
			UpdatedAt: updatedAt,
			Artifacts: []IntakeEnrichmentArtifact{{
				Type: "github_comment",
				URL:  "https://github.com/teslashibe/verum/issues/123#issuecomment-1",
			}},
		},
		Workspace: workspace,
	})
	if err != nil {
		t.Fatalf("BuildIntakeRequest: %v", err)
	}
	if !ok {
		t.Fatal("ok = false, want true")
	}
	if req.Event != IntakeRequestEvent || req.SchemaVersion != IntakeSchemaVersion {
		t.Fatalf("request version = %#v", req)
	}
	if req.IdempotencyKey != "github:teslashibe/verum:issues/123:intake-ready:v4" {
		t.Fatalf("IdempotencyKey = %q", req.IdempotencyKey)
	}
	if req.Source.Repo != "teslashibe/verum" || req.Source.IssueNumber != 123 || req.Source.Author != "octo" {
		t.Fatalf("Source = %#v", req.Source)
	}
	if got := strings.Join(req.Source.Labels, ","); got != "agent:intake-ready,app:verum" {
		t.Fatalf("labels = %q", got)
	}
	if req.Enrichment.Status != "complete" || req.Enrichment.Summary == "" || len(req.Enrichment.Artifacts) != 1 {
		t.Fatalf("Enrichment = %#v", req.Enrichment)
	}
	if req.WorkspaceHint != "verum" || req.RoutingHints.AppKey != "verum" || req.RoutingHints.PrimaryRepo != "teslashibe/verum" {
		t.Fatalf("routing = hint %q hints %#v", req.WorkspaceHint, req.RoutingHints)
	}
	wantRepos := "teslashibe/agent-pipeline-go,teslashibe/shared-packages,teslashibe/verum"
	if got := strings.Join(req.RoutingHints.CandidateRepos, ","); got != wantRepos {
		t.Fatalf("CandidateRepos = %q, want %q", got, wantRepos)
	}

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	for _, field := range []string{`"workspace_hint":"verum"`, `"routing_hints"`, `"enrichment"`, `"idempotency_key"`} {
		if !strings.Contains(string(data), field) {
			t.Fatalf("payload %s missing %s", data, field)
		}
	}
}

func TestBuildIntakeRequestConfiguredReadyLabel(t *testing.T) {
	t.Parallel()

	req, ok, err := BuildIntakeRequest(IntakeBuildInput{
		Repo:         "teslashibe/smore",
		ReadyLabel:   "team:intake-ready",
		EventVersion: "42",
		Issue: Issue{
			Number: 7,
			Labels: []string{"team:intake-ready"},
		},
	})
	if err != nil {
		t.Fatalf("BuildIntakeRequest: %v", err)
	}
	if !ok {
		t.Fatal("ok = false, want true")
	}
	if req.IdempotencyKey != "github:teslashibe/smore:issues/7:team-intake-ready:42" {
		t.Fatalf("IdempotencyKey = %q", req.IdempotencyKey)
	}
}

func TestBuildIntakeRequestSkipsWhenReadyLabelMissing(t *testing.T) {
	t.Parallel()

	req, ok, err := BuildIntakeRequest(IntakeBuildInput{
		Repo: "teslashibe/verum",
		Issue: Issue{
			Number: 123,
			Labels: []string{"bug"},
		},
	})
	if err != nil {
		t.Fatalf("BuildIntakeRequest: %v", err)
	}
	if ok || req != nil {
		t.Fatalf("request = %#v, ok = %v; want skipped", req, ok)
	}
}

func TestBuildIntakeRequestValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   IntakeBuildInput
		wantErr string
	}{
		{
			name: "missing repo",
			input: IntakeBuildInput{
				Issue: Issue{Number: 1, Labels: []string{DefaultIntakeReadyLabel}},
			},
			wantErr: "repo is required",
		},
		{
			name: "missing issue number",
			input: IntakeBuildInput{
				Repo:  "teslashibe/verum",
				Issue: Issue{Labels: []string{DefaultIntakeReadyLabel}},
			},
			wantErr: "issue number is required",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := BuildIntakeRequest(tc.input)
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestBuildIntakeRequestDefaultsEnrichmentStatusAndVersion(t *testing.T) {
	t.Parallel()

	req, ok, err := BuildIntakeRequest(IntakeBuildInput{
		Repo:  "teslashibe/verum",
		Issue: Issue{Number: 1, Labels: []string{"Agent:Intake-Ready"}},
	})
	if err != nil {
		t.Fatalf("BuildIntakeRequest: %v", err)
	}
	if !ok {
		t.Fatal("ok = false, want true")
	}
	if req.Enrichment.Status != "complete" {
		t.Fatalf("Enrichment.Status = %q, want complete", req.Enrichment.Status)
	}
	if !strings.HasSuffix(req.IdempotencyKey, ":intake-ready:v0") {
		t.Fatalf("IdempotencyKey = %q", req.IdempotencyKey)
	}
}
