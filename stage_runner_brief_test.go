package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlanImplementationBriefUsesStandaloneProviderStore(t *testing.T) {
	orig := RunProviderStageFunc
	defer func() { RunProviderStageFunc = orig }()
	called := false
	RunProviderStageFunc = func(_ context.Context, _ PipelineConfig, stage, _, _ string) (*StageResult, error) {
		called = true
		if stage != "plan" {
			t.Fatalf("stage=%q", stage)
		}
		return &StageResult{Result: "safe standalone brief"}, nil
	}

	result, err := runStandalonePlanningStage(context.Background(), PipelineConfig{
		Provider: ProviderCodex, Repo: "teslashibe/agent-pipeline-go", IssueNumber: 88,
		RepoDir: t.TempDir(), StageTimeout: time.Second,
	}, "implementation brief prompt")
	if err != nil {
		t.Fatal(err)
	}
	if !called || result.Result != "safe standalone brief" {
		t.Fatalf("called=%v result=%#v", called, result)
	}
}

func TestPlanImplementationBriefInjectsRepositoryRulesIntoProviderPrompt(t *testing.T) {
	rulesDir := t.TempDir()
	rule := "---\ndescription: standalone planning rule\nalwaysApply: true\n---\nSTANDALONE_PLAN_RULE_SENTINEL\n"
	if err := os.WriteFile(filepath.Join(rulesDir, "planning.mdc"), []byte(rule), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := RunProviderStageFunc
	defer func() { RunProviderStageFunc = orig }()
	var prompt string
	RunProviderStageFunc = func(_ context.Context, _ PipelineConfig, _, _, gotPrompt string) (*StageResult, error) {
		prompt = gotPrompt
		return &StageResult{Result: "brief"}, nil
	}
	cfg := PipelineConfig{Provider: ProviderCodex, RulesDir: rulesDir, InjectAll: true, StageTimeout: time.Second}
	if _, err := runStandalonePlanningStage(context.Background(), cfg, injectRules("base prompt", cfg, "plan")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "STANDALONE_PLAN_RULE_SENTINEL") {
		t.Fatalf("provider prompt missing injected rule: %q", prompt)
	}
}
