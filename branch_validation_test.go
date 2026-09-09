package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeBranchValidationGitHub struct {
	issues map[string]*Issue
	calls  []string
}

func (f *fakeBranchValidationGitHub) FetchIssue(_ context.Context, repo string, number int) (*Issue, error) {
	key := repoIssueKey(repo, number)
	f.calls = append(f.calls, key)
	if issue, ok := f.issues[key]; ok {
		return issue, nil
	}
	return nil, errors.New("not found: " + key)
}

func repoIssueKey(repo string, number int) string {
	return repo + "#" + strconv.Itoa(number)
}

type fakeBranchValidationResolver struct {
	shas map[string]string
}

func (f fakeBranchValidationResolver) ResolveRef(_ context.Context, _ string, ref string) (string, error) {
	if sha, ok := f.shas[ref]; ok {
		return sha, nil
	}
	return "", errors.New("unknown ref: " + ref)
}

func TestExtractAcceptanceCriteria(t *testing.T) {
	body := strings.Join([]string{
		"## Acceptance Criteria",
		"- [ ] A new command exists.",
		"- [x] The validator is read-only.",
		"* [ ] Star bullet criterion.",
		"- not a checkbox",
		"",
	}, "\n")
	got := extractAcceptanceCriteria(body)
	want := []string{"A new command exists.", "The validator is read-only.", "Star bullet criterion."}
	if len(got) != len(want) {
		t.Fatalf("got %d criteria %#v", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("criterion[%d] = %q want %q", i, got[i], want[i])
		}
	}
}

func TestBuildBranchValidationPromptContract(t *testing.T) {
	req := BranchValidationRequest{
		Repo:       "teslashibe/agent-pipeline-go",
		FeatureRef: "feature/smore-app-first",
		BaseRef:    "main",
		FocusAreas: []string{"migrations", "security"},
		Commands:   []string{"go test ./..."},
	}
	issues := []BranchValidationIssue{{
		Ref:                "teslashibe/agent-pipeline-go#86",
		Title:              "Add final feature-branch validation agent",
		Body:               "Body text here.",
		AcceptanceCriteria: []string{"Report starts with PASS/FAIL.", "Runs read-only."},
	}}
	prompt := buildBranchValidationPrompt(req, issues, "abc123def456", "", nil)

	mustContain := []string{
		"feature/smore-app-first",
		"abc123def456",
		"Do NOT validate `main`",
		"READ-ONLY",
		"teslashibe/agent-pipeline-go#86",
		"Report starts with PASS/FAIL.",
		"migrations",
		"security",
		"go test ./...",
		`"PASS"`,
		`"PASS WITH RISKS"`,
		`"FAIL"`,
		"ac_checklist",
	}
	for _, want := range mustContain {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q\n---\n%s", want, prompt)
		}
	}
}

func TestParseBranchValidationReport(t *testing.T) {
	now := time.Date(2026, 6, 29, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		raw         string
		wantVerdict string
		wantFinding bool
	}{
		{
			name:        "pass",
			raw:         "PASS\n{\"summary\":\"clean\",\"findings\":[],\"commands\":[{\"command\":\"go test ./...\",\"status\":\"pass\"}],\"ac_checklist\":[{\"issue\":\"x#1\",\"criterion\":\"c\",\"status\":\"met\"}]}",
			wantVerdict: BranchValidationPass,
		},
		{
			name:        "pass with risks before pass",
			raw:         "PASS WITH RISKS\n{\"summary\":\"ok but\",\"findings\":[{\"severity\":\"low\",\"risk\":\"minor\"}]}",
			wantVerdict: BranchValidationPassWithRisks,
			wantFinding: true,
		},
		{
			name:        "fail",
			raw:         "FAIL\n{\"summary\":\"broken\",\"findings\":[{\"severity\":\"critical\",\"issues\":[\"x#1\"],\"files\":[\"a.go\"],\"risk\":\"crash\",\"suggested_fix\":\"guard nil\"}]}",
			wantVerdict: BranchValidationFail,
			wantFinding: true,
		},
		{
			name:        "malformed falls back to fail",
			raw:         "the model rambled without a verdict or json",
			wantVerdict: BranchValidationFail,
		},
		{
			name:        "empty falls back to fail",
			raw:         "",
			wantVerdict: BranchValidationFail,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			report := parseBranchValidationReport(tc.raw, now)
			if report.Verdict != tc.wantVerdict {
				t.Fatalf("verdict = %q want %q", report.Verdict, tc.wantVerdict)
			}
			if tc.wantFinding && len(report.Findings) == 0 {
				t.Fatalf("expected findings, got none")
			}
			if report.RawOutput != tc.raw {
				t.Fatalf("raw output not retained")
			}
		})
	}
}

func TestBranchValidationServiceHappyPath(t *testing.T) {
	restore := stubBranchValidationProvider("PASS\n{\"summary\":\"all met at featuresha000\",\"findings\":[],\"commands\":[],\"ac_checklist\":[{\"issue\":\"teslashibe/agent-pipeline-go#86\",\"criterion\":\"x\",\"status\":\"met\"}]}")
	defer restore()

	store := &fakeBranchValidationStore{}
	svc := BranchValidationService{
		GitHub: &fakeBranchValidationGitHub{issues: map[string]*Issue{
			"teslashibe/agent-pipeline-go#86": {Number: 86, Title: "Add validator", Body: "- [ ] Works."},
		}},
		Resolver: fakeBranchValidationResolver{shas: map[string]string{
			"feature/x": "featuresha000",
			"main":      "mainsha111",
		}},
		Store: store,
	}
	report, err := svc.Validate(context.Background(), BranchValidationRequest{
		RepoDir:    "/tmp/checkout",
		Repo:       "teslashibe/agent-pipeline-go",
		FeatureRef: "feature/x",
		BaseRef:    "main",
		Issues:     []string{"86"},
	})
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if report.Verdict != BranchValidationPass {
		t.Fatalf("verdict = %q", report.Verdict)
	}
	if report.FeatureSHA != "featuresha000" || report.FeatureRef != "feature/x" {
		t.Fatalf("report refs = %#v", report)
	}
	if len(report.Issues) != 1 || report.Issues[0] != "teslashibe/agent-pipeline-go#86" {
		t.Fatalf("issues = %#v", report.Issues)
	}
	if store.written == nil {
		t.Fatalf("report was not persisted")
	}
	if store.written.Verdict != BranchValidationPass {
		t.Fatalf("persisted verdict = %q", store.written.Verdict)
	}
}

func TestBranchValidationServiceDriftGuard(t *testing.T) {
	restore := stubBranchValidationProvider("PASS\n{}")
	defer restore()

	svc := BranchValidationService{
		GitHub: &fakeBranchValidationGitHub{issues: map[string]*Issue{
			"teslashibe/agent-pipeline-go#86": {Number: 86, Title: "x", Body: ""},
		}},
		Resolver: fakeBranchValidationResolver{shas: map[string]string{
			"feature/reverted": "samesha",
			"main":             "samesha",
		}},
	}
	_, err := svc.Validate(context.Background(), BranchValidationRequest{
		RepoDir:    "/tmp",
		Repo:       "teslashibe/agent-pipeline-go",
		FeatureRef: "feature/reverted",
		BaseRef:    "main",
		Issues:     []string{"86"},
	})
	if err == nil {
		t.Fatalf("expected drift guard error")
	}
	if IssueStackErrorCodeFor(err) != IssueStackErrorValidationFailed {
		t.Fatalf("error code = %q", IssueStackErrorCodeFor(err))
	}
	if !strings.Contains(err.Error(), "refusing to validate base/main") {
		t.Fatalf("error = %v", err)
	}
}

func TestBranchValidationServiceAllowsExplicitMain(t *testing.T) {
	restore := stubBranchValidationProvider("PASS\n{\"summary\":\"ok\"}")
	defer restore()

	svc := BranchValidationService{
		GitHub: &fakeBranchValidationGitHub{issues: map[string]*Issue{
			"teslashibe/agent-pipeline-go#86": {Number: 86, Title: "x", Body: ""},
		}},
		Resolver: fakeBranchValidationResolver{shas: map[string]string{"main": "mainsha"}},
	}
	report, err := svc.Validate(context.Background(), BranchValidationRequest{
		RepoDir:    "/tmp",
		Repo:       "teslashibe/agent-pipeline-go",
		FeatureRef: "main",
		BaseRef:    "main",
		Issues:     []string{"86"},
	})
	if err != nil {
		t.Fatalf("validate main explicitly: %v", err)
	}
	if report.FeatureRef != "main" {
		t.Fatalf("feature ref = %q", report.FeatureRef)
	}
}

func TestBranchValidationServiceValidatesInputs(t *testing.T) {
	svc := BranchValidationService{}
	if _, err := svc.Validate(context.Background(), BranchValidationRequest{FeatureRef: "", Issues: []string{"1"}}); err == nil {
		t.Fatalf("expected error for empty feature ref")
	}
	if _, err := svc.Validate(context.Background(), BranchValidationRequest{FeatureRef: "feature/x"}); err == nil {
		t.Fatalf("expected error for no issues")
	}
}

func TestResolveBranchValidationIssueRef(t *testing.T) {
	repo, number, err := resolveBranchValidationIssueRef("teslashibe/agent-pipeline-go#86", "other/repo")
	if err != nil || repo != "teslashibe/agent-pipeline-go" || number != 86 {
		t.Fatalf("explicit ref => %q %d %v", repo, number, err)
	}
	repo, number, err = resolveBranchValidationIssueRef("90", "teslashibe/agent-pipeline-go")
	if err != nil || repo != "teslashibe/agent-pipeline-go" || number != 90 {
		t.Fatalf("bare number => %q %d %v", repo, number, err)
	}
	if _, _, err := resolveBranchValidationIssueRef("90", ""); err == nil {
		t.Fatalf("expected error for bare number without repo")
	}
}

type fakeBranchValidationStore struct {
	written *BranchValidationReport
}

func (s *fakeBranchValidationStore) WriteReport(report *BranchValidationReport) error {
	s.written = report
	return nil
}

func stubBranchValidationProvider(output string) func() {
	orig := RunProviderStageFunc
	RunProviderStageFunc = func(_ context.Context, _ PipelineConfig, _, _, _ string) (*StageResult, error) {
		return &StageResult{Result: output, Output: output}, nil
	}
	return func() { RunProviderStageFunc = orig }
}

func TestBranchValidationServiceFailsWhenOutputDoesNotCiteFeatureSHA(t *testing.T) {
	restore := stubBranchValidationProvider("PASS\n{\"summary\":\"all met\",\"findings\":[]}")
	defer restore()

	svc := BranchValidationService{
		GitHub: &fakeBranchValidationGitHub{issues: map[string]*Issue{
			"teslashibe/agent-pipeline-go#86": {Number: 86, Title: "Add validator", Body: "- [ ] Works."},
		}},
		Resolver: fakeBranchValidationResolver{shas: map[string]string{
			"feature/x": "featuresha000",
			"main":      "mainsha111",
		}},
	}
	report, err := svc.Validate(context.Background(), BranchValidationRequest{
		RepoDir:    "/tmp/checkout",
		Repo:       "teslashibe/agent-pipeline-go",
		FeatureRef: "feature/x",
		BaseRef:    "main",
		Issues:     []string{"86"},
	})
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if report.Verdict != BranchValidationFail {
		t.Fatalf("verdict = %q, want FAIL", report.Verdict)
	}
	if len(report.Findings) == 0 || !strings.Contains(report.Findings[len(report.Findings)-1].Risk, "featuresha") {
		t.Fatalf("findings = %#v", report.Findings)
	}
}

func TestBranchValidationHostFailureIsTypedAndHasNoSyntheticFinding(t *testing.T) {
	providerRestore := stubBranchValidationProvider("PASS\n{\"summary\":\"should not run\"}")
	defer providerRestore()
	originalRunner := RunHostVerificationFunc
	defer func() { RunHostVerificationFunc = originalRunner }()
	RunHostVerificationFunc = func(_ context.Context, _ HostVerificationRequest) (*HostVerificationReport, error) {
		return &HostVerificationReport{Status: HostVerificationReportFailed, FailureReason: "command failed"}, nil
	}
	store := &fakeBranchValidationStore{}
	svc := BranchValidationService{
		GitHub: &fakeBranchValidationGitHub{issues: map[string]*Issue{
			"teslashibe/agent-pipeline-go#86": {Number: 86, Title: "x", Body: ""},
		}},
		Resolver: fakeBranchValidationResolver{shas: map[string]string{"feature/x": "featuresha000", "main": "basesha000"}},
		Store:    store,
	}
	report, err := svc.Validate(context.Background(), BranchValidationRequest{
		RepoDir: "/tmp/checkout", Repo: "teslashibe/agent-pipeline-go", FeatureRef: "feature/x", BaseRef: "main", Issues: []string{"86"},
		HostVerification: &HostVerificationConfig{Commands: []HostVerificationCommand{{Target: "package/x", Command: "true"}}},
	})
	var hostErr *HostVerificationError
	if !errors.As(err, &hostErr) || !errors.Is(err, ErrHostVerificationFailed) {
		t.Fatalf("error = %v, want typed host verification failure", err)
	}
	if report == nil || report.HostVerification == nil || len(report.Findings) != 0 || store.written != report {
		t.Fatalf("report = %#v, stored = %#v; want persisted host-only failure", report, store.written)
	}
}

func TestFormatBranchValidationReportStartsWithVerdict(t *testing.T) {
	report := &BranchValidationReport{Verdict: BranchValidationPassWithRisks, Summary: "ok", Findings: []BranchValidationFinding{{Severity: "low", Risk: "minor"}}}
	data, err := FormatBranchValidationReport(report)
	if err != nil {
		t.Fatalf("format: %v", err)
	}
	if !strings.HasPrefix(string(data), BranchValidationPassWithRisks+"\n") {
		t.Fatalf("formatted report = %s", string(data))
	}
	jsonPart := strings.TrimPrefix(string(data), BranchValidationPassWithRisks+"\n")
	var decoded BranchValidationReport
	if err := json.Unmarshal([]byte(jsonPart), &decoded); err != nil {
		t.Fatalf("decode json part: %v", err)
	}
	if decoded.Verdict != BranchValidationPassWithRisks {
		t.Fatalf("decoded verdict = %q", decoded.Verdict)
	}
}

func TestParseBranchValidationReportUsesLastVerdictBlock(t *testing.T) {
	raw := `OUTPUT CONTRACT:
FAIL
{
  "summary": "template example",
  "findings": [
    {"severity":"critical|high|medium|low","issues":["owner/repo#123"],"files":["path/to/file.go"],"risk":"exact risk this blocks or threatens","suggested_fix":"specific suggested fix"}
  ]
}
tokens used
150,015
PASS WITH RISKS
{
  "summary": "Validated feature at b81a262b14f74bac633526f89f25bf3140d3682f",
  "findings": [
    {"severity":"low","issues":["teslashibe/agent-pipeline-go#113"],"files":["go.mod"],"risk":"commands could not execute in read-only sandbox","suggested_fix":"run commands in writable CI"}
  ],
  "commands": [
    {"command":"go test ./...","status":"fail","output":"operation not permitted"}
  ],
  "ac_checklist": []
}`
	report := parseBranchValidationReport(raw, time.Now())
	if report.Verdict != BranchValidationPassWithRisks {
		t.Fatalf("verdict = %q, want PASS WITH RISKS", report.Verdict)
	}
	if report.Summary != "Validated feature at b81a262b14f74bac633526f89f25bf3140d3682f" {
		t.Fatalf("summary = %q", report.Summary)
	}
	if len(report.Findings) != 1 || report.Findings[0].Risk != "commands could not execute in read-only sandbox" {
		t.Fatalf("findings = %#v", report.Findings)
	}
}

func TestBranchValidationRejectsUnresolvableComparisonBase(t *testing.T) {
	service := BranchValidationService{Resolver: fakeBranchValidationResolver{shas: map[string]string{"feature/x": "head"}}}
	_, err := service.Validate(context.Background(), BranchValidationRequest{Repo: "owner/repo", FeatureRef: "feature/x", BaseRef: "missing", Issues: []string{"1"}})
	if err == nil || !strings.Contains(err.Error(), "cannot resolve comparison base") {
		t.Fatalf("expected base resolution failure, got %v", err)
	}
}
