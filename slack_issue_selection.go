package pipeline

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type SlackIssueSelection struct {
	Repo      string
	Workspace string
	Number    int
}

var (
	slackOwnerRepoIssueRef = regexp.MustCompile(`(?i)\b([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([0-9]+)\b`)
	slackNamedIssueRef     = regexp.MustCompile(`(?i)\b([A-Za-z][A-Za-z0-9_.-]*)#([0-9]+)\b`)
	slackBareIssueRef      = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_/#-])(?:issue\s+|#)([0-9]+)\b`)
	slackStartBareIssueRef = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_/#-])start\s+(?:issue\s+|#)?([0-9]+)\b`)
)

func ParseSlackIssueSelections(text string) []SlackIssueSelection {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	found := map[string]SlackIssueSelection{}
	for _, m := range slackOwnerRepoIssueRef.FindAllStringSubmatch(text, -1) {
		n, _ := strconv.Atoi(m[2])
		addSlackIssueSelection(found, SlackIssueSelection{Repo: strings.TrimSpace(m[1]), Number: n})
	}
	withoutRepos := slackOwnerRepoIssueRef.ReplaceAllString(text, " ")
	for _, m := range slackNamedIssueRef.FindAllStringSubmatch(withoutRepos, -1) {
		n, _ := strconv.Atoi(m[2])
		addSlackIssueSelection(found, SlackIssueSelection{Workspace: strings.TrimSpace(m[1]), Number: n})
	}
	withoutNamed := slackNamedIssueRef.ReplaceAllString(withoutRepos, " ")
	for _, m := range slackBareIssueRef.FindAllStringSubmatch(withoutNamed, -1) {
		n, _ := strconv.Atoi(m[1])
		addSlackIssueSelection(found, SlackIssueSelection{Number: n})
	}
	for _, m := range slackStartBareIssueRef.FindAllStringSubmatch(withoutNamed, -1) {
		n, _ := strconv.Atoi(m[1])
		addSlackIssueSelection(found, SlackIssueSelection{Number: n})
	}
	out := make([]SlackIssueSelection, 0, len(found))
	for _, sel := range found {
		if sel.Number > 0 {
			out = append(out, sel)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		if out[i].Workspace != out[j].Workspace {
			return out[i].Workspace < out[j].Workspace
		}
		return out[i].Number < out[j].Number
	})
	return out
}

func addSlackIssueSelection(found map[string]SlackIssueSelection, sel SlackIssueSelection) {
	key := fmt.Sprintf("%s|%s|%d", strings.ToLower(sel.Repo), strings.ToLower(sel.Workspace), sel.Number)
	found[key] = sel
}
