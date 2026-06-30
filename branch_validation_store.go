package pipeline

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// BranchValidationStore persists branch validation reports so a run can be
// inspected after the fact. The report is also returned to the caller, so
// persistence is additive, not the only surfacing path.
type BranchValidationStore interface {
	WriteReport(report *BranchValidationReport) error
}

// BranchValidationStateDir returns the directory used to persist branch
// validation reports. It honors AGENT_BRANCH_VALIDATION_STATE_DIR, then
// AGENT_STATE_DIR/branch-validation, then a default under the user's home dir.
func BranchValidationStateDir() string {
	if d := strings.TrimSpace(os.Getenv("AGENT_BRANCH_VALIDATION_STATE_DIR")); d != "" {
		return d
	}
	if d := strings.TrimSpace(os.Getenv("AGENT_STATE_DIR")); d != "" {
		return filepath.Join(d, "branch-validation")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.TempDir()
	}
	return filepath.Join(home, ".agent-pipeline", "branch-validation")
}

// BranchValidationDiskStore writes one JSON report file per validation run.
type BranchValidationDiskStore struct {
	dir string
}

func NewBranchValidationDiskStore() *BranchValidationDiskStore {
	return &BranchValidationDiskStore{dir: BranchValidationStateDir()}
}

func NewBranchValidationDiskStoreAt(dir string) *BranchValidationDiskStore {
	if strings.TrimSpace(dir) == "" {
		return NewBranchValidationDiskStore()
	}
	return &BranchValidationDiskStore{dir: dir}
}

func (s *BranchValidationDiskStore) Dir() string {
	return s.dir
}

func (s *BranchValidationDiskStore) EnsureDir() error {
	return os.MkdirAll(s.dir, 0o755)
}

func (s *BranchValidationDiskStore) ReportFilePath(report *BranchValidationReport) string {
	return s.reportPath(branchValidationReportFileID(report))
}

func (s *BranchValidationDiskStore) WriteReport(report *BranchValidationReport) error {
	if report == nil {
		return fmt.Errorf("branch validation disk: report is required")
	}
	if err := s.EnsureDir(); err != nil {
		return err
	}
	if report.GeneratedAt.IsZero() {
		report.GeneratedAt = time.Now()
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("branch validation disk: marshal: %w", err)
	}
	id := branchValidationReportFileID(report)
	tmp := s.reportPath(id) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("branch validation disk: write tmp: %w", err)
	}
	if err := os.Rename(tmp, s.reportPath(id)); err != nil {
		return fmt.Errorf("branch validation disk: rename: %w", err)
	}
	return nil
}

func (s *BranchValidationDiskStore) ReadReport(id string) (*BranchValidationReport, bool) {
	data, err := os.ReadFile(s.reportPath(id))
	if err != nil {
		return nil, false
	}
	var report BranchValidationReport
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, false
	}
	return &report, true
}

func (s *BranchValidationDiskStore) reportPath(id string) string {
	return filepath.Join(s.dir, sanitizeIssueStackID(id)+".json")
}

func branchValidationReportFileID(report *BranchValidationReport) string {
	id := strings.TrimSpace(report.ReportID)
	if id == "" {
		id = defaultBranchValidationReportID
	}
	ref := strings.TrimSpace(report.FeatureRef)
	if ref == "" {
		return id
	}
	return id + "-" + ref
}
