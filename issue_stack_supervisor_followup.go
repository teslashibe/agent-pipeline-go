package pipeline

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func (s IssueStackSupervisor) createFollowUpIssues(ctx context.Context, stack *IssueStack, plans []HardeningTicketPlan, report *SupervisorReport, now time.Time) error {
	if len(plans) == 0 || s.GitHub == nil {
		return nil
	}
	for _, plan := range plans {
		signature := strings.TrimSpace(plan.Signature)
		if signature == "" || !plan.Needed {
			continue
		}
		if existing := issueStackFollowUpBySignature(stack, signature); existing != nil {
			if existing.IssueNumber > 0 || strings.TrimSpace(existing.URL) != "" {
				if err := s.ensureFollowUpNode(stack, existing, signature, now); err != nil {
					return err
				}
				report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHardeningTicket, SupervisorRecoveryNoAction, existing.Repo, existing.IssueNumber, "", 0, "follow-up issue already recorded for "+signature, now))
				continue
			}
			if err := s.reconcilePendingFollowUpIssue(ctx, stack, existing, plan, report, now); err != nil {
				return err
			}
			continue
		}
		repo := firstNonEmptyIntake(plan.Repo, stack.Repo)
		if s.GitHub != nil {
			issue, err := s.GitHub.FindIssueByBodySignature(ctx, repo, signature)
			if err != nil {
				return NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: reconcile follow-up issue failed", err)
			}
			if issue != nil && (issue.Number > 0 || strings.TrimSpace(firstNonEmptyIntake(issue.HTMLURL, issue.URL)) != "") {
				record := followUpRecordFromIssue(signature, repo, plan.Title, issue, now)
				upsertIssueStackFollowUp(stack, record, now)
				stack.appendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "recovered follow-up issue for "+signature, now)
				report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHardeningTicket, SupervisorRecoveryNoAction, repo, record.IssueNumber, "", 0, "recovered follow-up issue for "+signature, now))
				if err := s.persistSideEffect(stack); err != nil {
					return err
				}
				if err := s.ensureFollowUpNode(stack, &record, signature, now); err != nil {
					return err
				}
				continue
			}
		}
		upsertIssueStackFollowUp(stack, IssueStackFollowUpIssue{
			Signature: signature,
			Repo:      repo,
			Title:     strings.TrimSpace(plan.Title),
			CreatedAt: now,
			UpdatedAt: now,
		}, now)
		stack.appendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "reserved follow-up issue signature for "+signature, now)
		if err := s.persistSideEffect(stack); err != nil {
			return err
		}
		if err := s.createAndPersistFollowUpIssue(ctx, stack, plan, report, now); err != nil {
			return err
		}
	}
	return nil
}

// nodeManuallyValidated reports whether the operator manually validated and
// merged a node's PR via the manual-merge recovery path. Findings on such
// nodes are considered accepted, so the supervisor stops re-filing follow-ups.
func (s IssueStackSupervisor) nodeManuallyValidated(stack *IssueStack, nodeID string) bool {
	return s.hasAudit(stack, IssueStackAuditManualMergeRecovery, nodeID, "")
}

// recordFollowUpFailure downgrades a follow-up issue creation error to a
// non-fatal, operator-visible signal. The reconcile tick continues so that
// recovered node state is persisted and the failure is retried idempotently.
func (s IssueStackSupervisor) recordFollowUpFailure(stack *IssueStack, err error, report *SupervisorReport, now time.Time) {
	if err == nil {
		return
	}
	reason := "follow-up issue creation failed; will retry on next reconcile: " + err.Error()
	key := auditKey(IssueStackAuditFollowUpIssue, "", "creation-failed")
	s.auditOnce(stack, IssueStackAuditFollowUpIssue, "", key, reason, now)
	report.Decisions = append(report.Decisions, SupervisorDecision{
		Type: SupervisorDecisionHumanInput, Action: SupervisorRecoveryRequestHumanInput,
		Repo: stack.Repo, Severity: "warning", Reason: reason, CreatedAt: now,
	})
}

func (s IssueStackSupervisor) reconcilePendingFollowUpIssue(ctx context.Context, stack *IssueStack, existing *IssueStackFollowUpIssue, plan HardeningTicketPlan, report *SupervisorReport, now time.Time) error {
	signature := strings.TrimSpace(plan.Signature)
	repo := firstNonEmptyIntake(existing.Repo, plan.Repo, stack.Repo)
	if s.GitHub != nil {
		issue, err := s.GitHub.FindIssueByBodySignature(ctx, repo, signature)
		if err != nil {
			return NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: reconcile follow-up issue failed", err)
		}
		if issue != nil && (issue.Number > 0 || strings.TrimSpace(firstNonEmptyIntake(issue.HTMLURL, issue.URL)) != "") {
			record := followUpRecordFromIssue(signature, repo, firstNonEmptyIntake(existing.Title, plan.Title), issue, now)
			if !existing.CreatedAt.IsZero() {
				record.CreatedAt = existing.CreatedAt
			}
			upsertIssueStackFollowUp(stack, record, now)
			stack.appendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "recovered follow-up issue for "+signature, now)
			report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHardeningTicket, SupervisorRecoveryNoAction, repo, record.IssueNumber, "", 0, "recovered follow-up issue for "+signature, now))
			if err := s.persistSideEffect(stack); err != nil {
				return err
			}
			return s.ensureFollowUpNode(stack, &record, signature, now)
		}
	}
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHardeningTicket, SupervisorRecoveryCreateHardening, repo, 0, "", 0, "pending follow-up signature not found on GitHub; creating "+signature, now))
	plan.Repo = repo
	return s.createAndPersistFollowUpIssue(ctx, stack, plan, report, now)
}

func (s IssueStackSupervisor) createAndPersistFollowUpIssue(ctx context.Context, stack *IssueStack, plan HardeningTicketPlan, report *SupervisorReport, now time.Time) error {
	signature := strings.TrimSpace(plan.Signature)
	repo := firstNonEmptyIntake(plan.Repo, stack.Repo)
	issue, err := s.GitHub.CreateIssue(ctx, repo, plan.Title, plan.Body, plan.Labels)
	if err != nil {
		return NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: create follow-up issue failed", err)
	}
	record := followUpRecordFromIssue(signature, repo, plan.Title, issue, now)
	upsertIssueStackFollowUp(stack, record, now)
	stack.appendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "created follow-up issue for "+signature, now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHardeningTicket, SupervisorRecoveryCreateHardening, repo, record.IssueNumber, "", 0, signature, now))
	if err := s.persistSideEffect(stack); err != nil {
		return err
	}
	return s.ensureFollowUpNode(stack, &record, signature, now)
}

func followUpRecordFromIssue(signature, repo, title string, issue *Issue, now time.Time) IssueStackFollowUpIssue {
	record := IssueStackFollowUpIssue{
		Signature: strings.TrimSpace(signature),
		Repo:      strings.TrimSpace(repo),
		Title:     strings.TrimSpace(title),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if issue != nil {
		record.IssueNumber = issue.Number
		record.URL = firstNonEmptyIntake(issue.HTMLURL, issue.URL)
		if strings.TrimSpace(record.Title) == "" {
			record.Title = strings.TrimSpace(issue.Title)
		}
	}
	return record
}

func (s IssueStackSupervisor) ensureFollowUpNode(stack *IssueStack, follow *IssueStackFollowUpIssue, signature string, now time.Time) error {
	if follow == nil || follow.IssueNumber <= 0 {
		return nil
	}
	repo := firstNonEmptyIntake(follow.Repo, stack.Repo)
	nodeID := IssueStackNodeID(TicketRef{Repo: repo, IssueNumber: follow.IssueNumber})
	if issueStackNodeByIDMutable(stack, nodeID) != nil {
		if stored := issueStackFollowUpBySignature(stack, signature); stored != nil && stored.NodeID == "" {
			stored.NodeID = nodeID
			stored.UpdatedAt = now
			return s.persistSideEffect(stack)
		}
		return nil
	}
	stack.Nodes = append(stack.Nodes, IssueStackNode{
		ID:          nodeID,
		IssueRef:    nodeID,
		Repo:        repo,
		IssueNumber: follow.IssueNumber,
		Status:      IssueStackNodePending,
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	if stored := issueStackFollowUpBySignature(stack, signature); stored != nil {
		stored.NodeID = nodeID
		stored.UpdatedAt = now
	}
	stack.Edges = issueStackEdges(stack.Nodes)
	stack.UpdatedAt = now
	stack.Version++
	stack.appendAudit(IssueStackAuditFollowUpIssue, nodeID, "", IssueStackNodePending, "added follow-up node for "+signature, now)
	return s.persistSideEffect(stack)
}

func (s IssueStackSupervisor) finalValidationFollowUpPlans(stack *IssueStack, now time.Time) []HardeningTicketPlan {
	if s.PipelineStore == nil {
		return nil
	}
	var plans []HardeningTicketPlan
	seen := map[string]bool{}
	add := func(repo, title, body, signature string) {
		signature = strings.TrimSpace(signature)
		if signature == "" || seen[signature] {
			return
		}
		seen[signature] = true
		plans = append(plans, HardeningTicketPlan{
			Repo: firstNonEmptyIntake(repo, stack.Repo), Title: title, Body: body,
			Signature: signature, Occurrences: 1, Needed: true,
			Labels: []string{"agent:follow-up", "agent:final-validation"},
		})
	}
	for _, node := range stack.Nodes {
		if strings.TrimSpace(node.PipelineID) == "" {
			continue
		}
		if s.nodeManuallyValidated(stack, node.ID) {
			// The operator manually validated this node's PR and admin-merged it
			// into the feature branch, so its prior review/QA findings are
			// resolved. Re-filing follow-up issues for them would block the stack
			// on findings the operator already accepted.
			continue
		}
		st, ok := s.PipelineStore.ReadState(node.PipelineID)
		if !ok || st == nil {
			continue
		}
		repo := firstNonEmptyIntake(st.Repo, node.Repo, stack.Repo)
		if st.Review != nil && !st.Review.AllMet {
			for i, issue := range st.Review.BlockingIssues {
				title := firstNonEmptyIntake(issue, "Final Codex review finding")
				signature := finalValidationSignature(repo, node.IssueNumber, st.ID, "review", title, "")
				body := finalValidationFollowUpBody(signature, "Codex review", title, issue, now)
				add(repo, "Fix final review finding: "+title, body, signature)
				if i >= 9 {
					break
				}
			}
			for i, ac := range st.Review.Acceptance {
				if ac.Met {
					continue
				}
				title := firstNonEmptyIntake(ac.Criterion, "Unmet acceptance criterion")
				signature := finalValidationSignature(repo, node.IssueNumber, st.ID, "review_ac", title, ac.Reason)
				body := finalValidationFollowUpBody(signature, "Codex review acceptance criterion", title, ac.Reason, now)
				add(repo, "Fix unmet acceptance criterion: "+title, body, signature)
				if i >= 9 {
					break
				}
			}
		}
		if st.QARuntime == nil {
			continue
		}
		for _, report := range st.QARuntime.Reports {
			for i, finding := range report.Findings {
				if !finding.Blocking && !criticalQARuntimeFinding(finding) {
					continue
				}
				title := firstNonEmptyIntake(finding.Title, report.Summary, "Final QA/runtime finding")
				detail := firstNonEmptyIntake(finding.Detail, finding.Evidence, finding.RecommendedAction, report.Summary)
				signature := finalValidationSignature(repo, node.IssueNumber, st.ID, "qa:"+report.Lane, title, firstNonEmptyIntake(finding.Component, finding.Resource, finding.File, finding.Command))
				body := finalValidationFollowUpBody(signature, "QA/runtime "+report.Lane, title, detail, now)
				add(repo, "Fix final QA finding: "+title, body, signature)
				if i >= 19 {
					break
				}
			}
		}
	}
	return plans
}

func finalValidationSignature(repo string, issue int, pipelineID, source, title, discriminator string) string {
	parts := []string{"final_validation", repo, fmt.Sprint(issue), pipelineID, source, title, discriminator}
	for i := range parts {
		parts[i] = strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(parts[i])), "_"))
	}
	return strings.Join(parts, ":")
}

func finalValidationFollowUpBody(signature, source, title, detail string, now time.Time) string {
	return fmt.Sprintf("Final validation finding signature: `%s`\n\nSource: %s\nFinding: %s\nDetail: %s\nDetected at: %s\n", signature, source, title, firstNonEmptyIntake(detail, "n/a"), now.Format(time.RFC3339))
}
