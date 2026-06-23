package pipeline

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

const (
	IssueReadinessReadyToScope = "ready to scope"
	IssueReadinessReadyForDev  = "ready for dev"
	IssueReadinessInProgress   = "in progress"
	IssueReadinessBlocked      = "blocked"
	IssueReadinessNeedsReview  = "needs review"
)

var IssueReadinessOrder = []string{
	IssueReadinessReadyToScope,
	IssueReadinessReadyForDev,
	IssueReadinessInProgress,
	IssueReadinessBlocked,
	IssueReadinessNeedsReview,
}

type IssueDiscoveryGitHubReader interface {
	ListQueuedIssues(ctx context.Context, repo string, opts IssueListOptions) ([]DashboardIssue, error)
	FetchIssue(ctx context.Context, repo string, number int) (*Issue, error)
}

type IssueDiscoveryService struct {
	GitHub        IssueDiscoveryGitHubReader
	Workspaces    *WorkspaceRegistry
	IntakeStore   *IntakeDiskStore
	PipelineStore *DiskStore
	Labels        []string
	Limit         int
}

type IssueCandidate struct {
	Repo            string
	Workspace       string
	Number          int
	Title           string
	URL             string
	Readiness       string
	SuggestedAction string
	Labels          []string
}

func (s IssueDiscoveryService) Discover(ctx context.Context) ([]IssueCandidate, error) {
	var out []IssueCandidate
	if s.Workspaces == nil {
		return out, fmt.Errorf("issue discovery: workspace registry is required")
	}
	seen := map[string]bool{}
	var repoErrors []string
	reposQueried := 0
	for i := range s.Workspaces.Workspaces {
		w := s.Workspaces.Workspaces[i]
		for _, repo := range workspaceCandidateRepos(&w) {
			key := strings.TrimSpace(repo)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			reposQueried++
			candidates, err := s.discoverRepo(ctx, w, repo)
			if err != nil {
				repoErrors = append(repoErrors, fmt.Sprintf("%s: %v", key, err))
				continue
			}
			out = append(out, candidates...)
		}
	}
	out = mergeLocalIssueCandidates(out, s.localCandidates())
	if len(out) == 0 && reposQueried > 0 && len(repoErrors) == reposQueried {
		return out, fmt.Errorf("issue discovery: all repository queries failed: %s", strings.Join(repoErrors, "; "))
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := readinessRank(out[i].Readiness), readinessRank(out[j].Readiness)
		if ri != rj {
			return ri < rj
		}
		if out[i].Workspace != out[j].Workspace {
			return out[i].Workspace < out[j].Workspace
		}
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Number < out[j].Number
	})
	return out, nil
}

func (s IssueDiscoveryService) FetchCandidate(ctx context.Context, sel SlackIssueSelection) (IssueCandidate, error) {
	if strings.TrimSpace(sel.Repo) == "" && strings.TrimSpace(sel.Workspace) == "" && sel.Number > 0 {
		candidates, err := s.Discover(ctx)
		if err == nil {
			var matches []IssueCandidate
			for _, c := range candidates {
				if c.Number == sel.Number {
					matches = append(matches, c)
				}
			}
			if len(matches) == 1 {
				return matches[0], nil
			}
			if len(matches) > 1 {
				return IssueCandidate{}, fmt.Errorf("issue selection: issue #%d is ambiguous; use workspace#%d or owner/repo#%d", sel.Number, sel.Number, sel.Number)
			}
		}
	}
	repo, workspace, err := s.resolveSelection(sel)
	if err != nil {
		return IssueCandidate{}, err
	}
	if st, ok := s.findLocal(repo, sel.Number); ok {
		return st, nil
	}
	if s.GitHub == nil {
		return IssueCandidate{}, fmt.Errorf("issue discovery: GitHub reader is required for %s#%d", repo, sel.Number)
	}
	issue, err := s.GitHub.FetchIssue(ctx, repo, sel.Number)
	if err != nil {
		return IssueCandidate{}, err
	}
	if issue == nil {
		return IssueCandidate{}, fmt.Errorf("issue discovery: %s#%d was not found", repo, sel.Number)
	}
	return s.candidateFromIssue(workspace, repo, DashboardIssue{
		Number: issue.Number,
		Title:  issue.Title,
		URL:    firstNonEmptyIntake(issue.HTMLURL, issue.URL),
		State:  issue.State,
		Labels: issue.Labels,
		Author: issue.Author,
	}), nil
}

func (s IssueDiscoveryService) discoverRepo(ctx context.Context, w Workspace, repo string) ([]IssueCandidate, error) {
	if s.GitHub == nil {
		return nil, nil
	}
	limit := s.Limit
	if limit <= 0 {
		limit = 20
	}
	labels := s.Labels
	if len(labels) == 0 {
		labels = []string{DefaultIntakeReadyLabel, ScopedTicketLabel, ReadyForDevLabel, "agent:blocked", "agent:running", "needs-review", "needs review"}
	}
	byIssue := map[int]DashboardIssue{}
	for _, label := range labels {
		issues, err := s.GitHub.ListQueuedIssues(ctx, repo, IssueListOptions{Labels: []string{label}, Limit: limit})
		if err != nil {
			return nil, err
		}
		for _, issue := range issues {
			if issue.Number <= 0 {
				continue
			}
			existing, ok := byIssue[issue.Number]
			if !ok {
				byIssue[issue.Number] = issue
				continue
			}
			byIssue[issue.Number] = mergeDashboardIssue(existing, issue)
		}
	}
	out := make([]IssueCandidate, 0, len(byIssue))
	for _, issue := range byIssue {
		out = append(out, s.candidateFromIssue(w.ID, repo, issue))
	}
	return out, nil
}

func (s IssueDiscoveryService) candidateFromIssue(workspace, repo string, issue DashboardIssue) IssueCandidate {
	readiness := readinessFromLabels(issue.Labels)
	return IssueCandidate{
		Repo:            repo,
		Workspace:       workspace,
		Number:          issue.Number,
		Title:           issue.Title,
		URL:             issue.URL,
		Readiness:       readiness,
		SuggestedAction: suggestedActionForReadiness(readiness),
		Labels:          append([]string(nil), issue.Labels...),
	}
}

func (s IssueDiscoveryService) localCandidates() []IssueCandidate {
	var out []IssueCandidate
	if s.IntakeStore != nil {
		for _, st := range s.IntakeStore.ListStates() {
			if st == nil || strings.TrimSpace(st.SourceRepo) == "" || st.SourceIssue <= 0 {
				continue
			}
			readiness := readinessFromIntakeStatus(st.Status)
			out = append(out, IssueCandidate{
				Repo:            st.SourceRepo,
				Workspace:       st.AppKey,
				Number:          st.SourceIssue,
				Title:           st.SourceTitle,
				URL:             st.SourceIssueURL,
				Readiness:       readiness,
				SuggestedAction: suggestedActionForReadiness(readiness),
			})
		}
	}
	if s.PipelineStore != nil {
		for _, st := range s.PipelineStore.ListStates() {
			if st == nil || strings.TrimSpace(st.Repo) == "" || st.Issue <= 0 {
				continue
			}
			readiness := readinessFromPipelineState(st)
			out = append(out, IssueCandidate{
				Repo:            st.Repo,
				Workspace:       s.workspaceForRepo(st.Repo),
				Number:          st.Issue,
				Title:           fmt.Sprintf("%s#%d", st.Repo, st.Issue),
				Readiness:       readiness,
				SuggestedAction: suggestedActionForReadiness(readiness),
			})
		}
	}
	return out
}

func (s IssueDiscoveryService) findLocal(repo string, number int) (IssueCandidate, bool) {
	for _, c := range s.localCandidates() {
		if c.Repo == repo && c.Number == number {
			return c, true
		}
	}
	return IssueCandidate{}, false
}

func (s IssueDiscoveryService) resolveSelection(sel SlackIssueSelection) (string, string, error) {
	if sel.Number <= 0 {
		return "", "", fmt.Errorf("issue selection: issue number is required")
	}
	if strings.TrimSpace(sel.Repo) != "" {
		repo := strings.TrimSpace(sel.Repo)
		return repo, s.workspaceForRepo(repo), nil
	}
	if s.Workspaces == nil {
		return "", "", fmt.Errorf("issue selection: workspace registry is required")
	}
	if strings.TrimSpace(sel.Workspace) != "" {
		for i := range s.Workspaces.Workspaces {
			w := s.Workspaces.Workspaces[i]
			if strings.EqualFold(w.ID, sel.Workspace) || strings.EqualFold(w.DisplayName, sel.Workspace) {
				return w.PrimaryRepo, w.ID, nil
			}
		}
		return "", "", fmt.Errorf("issue selection: unknown workspace %q", sel.Workspace)
	}
	var matches []Workspace
	for _, c := range s.localCandidates() {
		if c.Number == sel.Number && strings.TrimSpace(c.Repo) != "" {
			return c.Repo, c.Workspace, nil
		}
	}
	for i := range s.Workspaces.Workspaces {
		matches = append(matches, s.Workspaces.Workspaces[i])
	}
	if len(matches) == 1 {
		return matches[0].PrimaryRepo, matches[0].ID, nil
	}
	return "", "", fmt.Errorf("issue selection: issue #%d is ambiguous; use workspace#%d or owner/repo#%d", sel.Number, sel.Number, sel.Number)
}

func (s IssueDiscoveryService) workspaceForRepo(repo string) string {
	if s.Workspaces == nil {
		return ""
	}
	for i := range s.Workspaces.Workspaces {
		w := s.Workspaces.Workspaces[i]
		if w.PrimaryRepo == repo || stringInSlice(w.DependencyRepos, repo) {
			return w.ID
		}
	}
	return ""
}

func mergeLocalIssueCandidates(base, local []IssueCandidate) []IssueCandidate {
	merged := make([]IssueCandidate, 0, len(base)+len(local))
	index := map[string]int{}
	for _, c := range base {
		key := issueCandidateKey(c)
		index[key] = len(merged)
		merged = append(merged, c)
	}
	for _, c := range local {
		key := issueCandidateKey(c)
		if i, ok := index[key]; ok {
			merged[i] = preferIssueCandidate(merged[i], c)
			continue
		}
		index[key] = len(merged)
		merged = append(merged, c)
	}
	return merged
}

func preferIssueCandidate(a, b IssueCandidate) IssueCandidate {
	if strings.TrimSpace(b.Title) == "" {
		b.Title = a.Title
	}
	if strings.TrimSpace(b.URL) == "" {
		b.URL = a.URL
	}
	if strings.TrimSpace(b.Workspace) == "" {
		b.Workspace = a.Workspace
	}
	return b
}

func mergeDashboardIssue(a, b DashboardIssue) DashboardIssue {
	if strings.TrimSpace(b.Title) == "" {
		b.Title = a.Title
	}
	if strings.TrimSpace(b.URL) == "" {
		b.URL = a.URL
	}
	if strings.TrimSpace(b.State) == "" {
		b.State = a.State
	}
	if strings.TrimSpace(b.Status) == "" {
		b.Status = a.Status
	}
	if strings.TrimSpace(b.Author) == "" {
		b.Author = a.Author
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = a.UpdatedAt
	}
	b.Labels = mergeIssueLabels(a.Labels, b.Labels)
	return b
}

func mergeIssueLabels(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, label := range append(append([]string{}, a...), b...) {
		key := strings.ToLower(strings.TrimSpace(label))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, strings.TrimSpace(label))
	}
	sort.Strings(out)
	return out
}

func issueCandidateKey(c IssueCandidate) string {
	return fmt.Sprintf("%s#%d", strings.TrimSpace(c.Repo), c.Number)
}

func readinessFromLabels(labels []string) string {
	switch {
	case hasAnyLabel(labels, []string{"agent:blocked", "blocked"}):
		return IssueReadinessBlocked
	case hasAnyLabel(labels, []string{"needs-review", "needs review", "agent:needs-review"}):
		return IssueReadinessNeedsReview
	case hasAnyLabel(labels, []string{"agent:running"}):
		return IssueReadinessInProgress
	case hasAnyLabel(labels, []string{ReadyForDevLabel}):
		return IssueReadinessReadyForDev
	default:
		return IssueReadinessReadyToScope
	}
}

func readinessFromIntakeStatus(status string) string {
	switch status {
	case IntakeStatusBlocked, IntakeStatusPaused:
		return IssueReadinessBlocked
	case IntakeStatusApprovedForDev:
		return IssueReadinessReadyForDev
	case IntakeStatusHandedOff:
		return IssueReadinessInProgress
	default:
		return IssueReadinessReadyToScope
	}
}

func readinessFromPipelineState(st *PipelineState) string {
	if st.Status == PipelineStatusPaused || st.Status == PipelineStatusFailed || st.Status == PipelineStatusManualReview {
		return IssueReadinessBlocked
	}
	if st.PRNumber > 0 || strings.Contains(strings.ToLower(st.Stage), "review") {
		return IssueReadinessNeedsReview
	}
	if st.Status == PipelineStatusRunning || st.Status == PipelineStatusRecovered {
		return IssueReadinessInProgress
	}
	return IssueReadinessInProgress
}

func suggestedActionForReadiness(readiness string) string {
	switch readiness {
	case IssueReadinessReadyForDev:
		return "start implementation"
	case IssueReadinessInProgress:
		return "check progress in the issue thread"
	case IssueReadinessBlocked:
		return "unblock or clarify next action"
	case IssueReadinessNeedsReview:
		return "review the current PR or verdict"
	default:
		return "open or resume scoping"
	}
}

func readinessRank(readiness string) int {
	for i, value := range IssueReadinessOrder {
		if value == readiness {
			return i
		}
	}
	return len(IssueReadinessOrder)
}
