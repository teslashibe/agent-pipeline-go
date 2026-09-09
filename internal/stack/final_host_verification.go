package stack

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

// finalHostVerificationConfig returns the policy's normalized contract without
// mutating the policy object. An absent config keeps the legacy final-review
// path unchanged.
func finalHostVerificationConfig(stack *IssueStack) (*pipeline.HostVerificationConfig, error) {
	if stack == nil || stack.Supervisor.Policy.HostVerification == nil {
		return nil, nil
	}
	normalized, err := pipeline.NormalizeHostVerificationConfig(*stack.Supervisor.Policy.HostVerification)
	if err != nil {
		return nil, err
	}
	return &normalized, nil
}

// finalHostVerificationCacheValid is deliberately stricter than a boolean
// "passed" marker. It binds cached readiness to the current source checkout,
// requested branch, and the complete normalized command contract.
func finalHostVerificationCacheValid(ctx context.Context, stack *IssueStack, report *pipeline.HostVerificationReport, expectedCommit string) bool {
	config, err := finalHostVerificationConfig(stack)
	if err != nil {
		return false
	}
	if config == nil {
		return true
	}
	if report == nil || !report.Valid || report.Status != pipeline.HostVerificationReportPassed {
		return false
	}
	if strings.TrimSpace(report.SourceRef) != strings.TrimSpace(stack.FeatureBranch) {
		return false
	}
	if expectedCommit != "" && strings.TrimSpace(report.CommitSHA) != strings.TrimSpace(expectedCommit) {
		return false
	}
	configSHA, err := pipeline.HostVerificationConfigSHA256(*config)
	if err != nil || strings.TrimSpace(report.ConfigSHA256) != strings.TrimSpace(configSHA) {
		return false
	}
	return pipeline.CheckHostVerificationFreshness(ctx, report) == nil
}

// finalHostVerificationBlockUnchanged lets a persisted command failure remain
// a stable gate across supervisor ticks. It still probes the current source
// (using a temporary validity bit only for the comparison), so a source or
// checkout change starts a fresh attempt. An operator can also clear the gate
// through the normal final-repair/recovery path.
func finalHostVerificationBlockUnchanged(ctx context.Context, stack *IssueStack, report *pipeline.HostVerificationReport, currentHead string) bool {
	config, err := finalHostVerificationConfig(stack)
	if err != nil || config == nil || report == nil || report.Valid {
		return false
	}
	if strings.TrimSpace(report.SourceRef) != strings.TrimSpace(stack.FeatureBranch) || strings.TrimSpace(report.CommitSHA) != strings.TrimSpace(currentHead) {
		return false
	}
	configSHA, err := pipeline.HostVerificationConfigSHA256(*config)
	if err != nil || strings.TrimSpace(report.ConfigSHA256) != strings.TrimSpace(configSHA) {
		return false
	}
	probe := *report
	probe.Valid = true
	probe.Status = pipeline.HostVerificationReportPassed
	probe.InvalidatedReason = ""
	probe.FailureReason = ""
	return pipeline.CheckHostVerificationFreshness(ctx, &probe) == nil
}

func adversarialHostVerificationCacheValid(ctx context.Context, stack *IssueStack, adv *pipeline.IssueStackAdversarialFinal) bool {
	if stack == nil || stack.Supervisor.Policy.HostVerification == nil {
		return true
	}
	if adv == nil {
		return false
	}
	return finalHostVerificationCacheValid(ctx, stack, adv.HostVerification, strings.TrimSpace(adv.FeatureSHA))
}

func blockAdversarialHostVerification(stack *IssueStack, adv *pipeline.IssueStackAdversarialFinal, verification *pipeline.HostVerificationReport, cause error, now time.Time) {
	if stack == nil || adv == nil {
		return
	}
	reason := ""
	if verification != nil {
		reason = hostVerificationReportReason(verification)
	}
	if strings.TrimSpace(reason) == "" && cause != nil {
		reason = cause.Error()
	}
	if strings.TrimSpace(reason) == "" {
		reason = "host verification failed"
	}
	message := "host verification blocked adversarial final: " + strings.TrimSpace(reason)
	adv.HostVerification = verification
	adv.Status = pipeline.IssueStackAdversarialHumanGate
	adv.Verdict = ""
	adv.Summary = message
	adv.FinishedAt = nil
	adv.UpdatedAt = now
	stack.BlockingReason = message
	stack.AppendAudit(IssueStackAuditAdversarialFinal, "", "", adv.Status, message, now)
}

// runFinalHostVerification executes the policy-owned lane once per final
// review attempt. The host runner generates the report; callers cannot supply
// evidence through stack state or a request payload.
func runFinalHostVerification(ctx context.Context, stack *IssueStack, repoDir, expectedCommit string) (*pipeline.HostVerificationReport, error) {
	config, err := finalHostVerificationConfig(stack)
	if err != nil {
		return nil, finalHostVerificationError(nil, err.Error())
	}
	if config == nil {
		return nil, nil
	}
	report, runErr := pipeline.RunHostVerificationFunc(ctx, pipeline.HostVerificationRequest{
		RepoDir:        firstNonEmptyIntake(repoDir, "."),
		SourceRef:      strings.TrimSpace(stack.FeatureBranch),
		ExpectedCommit: strings.TrimSpace(expectedCommit),
		Config:         *config,
	})
	if runErr != nil {
		var hostErr *pipeline.HostVerificationError
		if errors.As(runErr, &hostErr) {
			if hostErr.Report != nil {
				report = hostErr.Report
			}
			return report, runErr
		}
		return report, finalHostVerificationError(report, runErr.Error())
	}
	if report == nil {
		return nil, finalHostVerificationError(nil, "host runner returned no report")
	}
	if !report.Valid || report.Status != pipeline.HostVerificationReportPassed {
		return report, finalHostVerificationError(report, hostVerificationReportReason(report))
	}
	configSHA, hashErr := pipeline.HostVerificationConfigSHA256(*config)
	if hashErr != nil {
		return report, finalHostVerificationError(report, hashErr.Error())
	}
	if strings.TrimSpace(report.ConfigSHA256) != strings.TrimSpace(configSHA) {
		return report, finalHostVerificationError(report, "host runner returned evidence for a different verification config")
	}
	if strings.TrimSpace(report.SourceRef) != strings.TrimSpace(stack.FeatureBranch) {
		return report, finalHostVerificationError(report, "host runner returned evidence for a different feature ref")
	}
	if expectedCommit != "" && strings.TrimSpace(report.CommitSHA) != strings.TrimSpace(expectedCommit) {
		return report, finalHostVerificationError(report, fmt.Sprintf("host runner returned evidence for commit %s, expected %s", shortFinalHostSHA(report.CommitSHA), shortFinalHostSHA(expectedCommit)))
	}
	return report, nil
}

func finalHostVerificationError(report *pipeline.HostVerificationReport, reason string) error {
	return &pipeline.HostVerificationError{Report: report, Reason: strings.TrimSpace(reason)}
}

func hostVerificationReportReason(report *pipeline.HostVerificationReport) string {
	if report == nil {
		return "host runner returned no report"
	}
	if reason := strings.TrimSpace(report.InvalidatedReason); reason != "" {
		return reason
	}
	if reason := strings.TrimSpace(report.FailureReason); reason != "" {
		return reason
	}
	for _, command := range report.Commands {
		if command.Status != pipeline.HostVerificationCommandPassed {
			return firstNonEmptyIntake(command.Error, fmt.Sprintf("verification command %q did not pass", command.Target))
		}
	}
	return "host verification did not produce a passing report"
}

func invalidateFinalHostVerification(report *pipeline.HostVerificationReport, reason string) {
	if report == nil {
		return
	}
	report.Valid = false
	report.Status = pipeline.HostVerificationReportInvalidated
	if strings.TrimSpace(report.InvalidatedReason) == "" {
		report.InvalidatedReason = strings.TrimSpace(reason)
	}
}

// blockFinalHostVerification records an execution-gate failure as persisted
// human input. It intentionally does not synthesize a product finding or call
// the repair/follow-up machinery: command failures belong to the project test
// lane and must be fixed or rerun with fresh evidence.
func (s IssueStackFinalValidationService) blockFinalHostVerification(stack *IssueStack, fv *pipeline.IssueStackFinalValidation, supervisorReport *SupervisorReport, verification *pipeline.HostVerificationReport, cause error, now time.Time) error {
	if stack == nil || fv == nil {
		return finalHostVerificationError(verification, "final host verification requires stack state")
	}
	reason := ""
	if verification != nil {
		reason = hostVerificationReportReason(verification)
	}
	if cause != nil && strings.TrimSpace(reason) == "" {
		reason = cause.Error()
	}
	if reason == "" {
		reason = "host verification failed"
	}
	message := "host verification blocked final readiness: " + reason
	fv.HostVerification = verification
	fv.EvidenceStale = true
	if err := s.blockFinalIntegration(stack, supervisorReport, message, now); err != nil {
		return finalHostVerificationError(verification, err.Error())
	}
	return nil
}

func shortFinalHostSHA(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 12 {
		return value[:12]
	}
	return value
}
