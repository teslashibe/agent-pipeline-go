package pipeline

import (
	"regexp"
	"strings"
)

// PostMergeMarker is the canonical prefix a ticket author uses to declare that
// an acceptance criterion is only verifiable after merge/deploy and is therefore
// an accepted post-merge residual. A marked criterion is exempt from the intake
// lint and maps to a `deferred` verdict automatically at review time (#154).
const PostMergeMarker = "post-merge:"

// postMergePatterns match acceptance-criteria phrasings that cannot be
// demonstrated inside a pull-request diff — they require validating after a real
// deploy or against a live/real run. #83 burned all five review iterations on
// exactly such a criterion ("validate with a real workflow run"); the intake
// lint exists to catch these before a run starts.
//
// The set is intentionally heuristic. It is exercised in both directions by
// ac_lint_test.go so a too-aggressive (blocks legitimate ACs) or too-lax (lets
// #83-style ACs through) change is caught.
var postMergePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bvalidate\b.*\breal\b.*\b(run|workflow|deploy)`),
	regexp.MustCompile(`(?i)\breal\b.*\bworkflow run\b`),
	regexp.MustCompile(`(?i)\bafter\b.*\bdeploy`),
	regexp.MustCompile(`(?i)\bpost[- ]?deploy`),
	regexp.MustCompile(`(?i)\bpost[- ]?merge\b`),
	regexp.MustCompile(`(?i)\bin production\b`),
	regexp.MustCompile(`(?i)\bonce (?:deployed|merged|live|released)\b`),
	regexp.MustCompile(`(?i)\bverify\b.*\b(?:live|production|prod)\b`),
	regexp.MustCompile(`(?i)\bvalidate[- ]after[- ]deploy\b`),
	regexp.MustCompile(`(?i)\bend[- ]to[- ]end\b.*\b(?:live|real|production)\b`),
	regexp.MustCompile(`(?i)\bagainst (?:a )?(?:live|real|running|production)\b`),
	regexp.MustCompile(`(?i)\bsmoke test\b.*\b(?:deploy|production|prod|live)\b`),
}

// ACLintFinding reports one acceptance criterion that describes post-merge
// verification but is not marked with the PostMergeMarker.
type ACLintFinding struct {
	Index     int    // position in the input slice
	Criterion string // the offending criterion text (marker stripped if present)
	Pattern   string // the matched pattern, for operator diagnostics
}

// IsPostMergeMarked reports whether an acceptance criterion carries the explicit
// PostMergeMarker prefix. Matching is case-insensitive and tolerant of leading
// markdown list/checkbox syntax so it works on both raw criteria and rendered
// checklist lines.
func IsPostMergeMarked(criterion string) bool {
	return strings.HasPrefix(strings.ToLower(stripACPrefix(criterion)), PostMergeMarker)
}

// StripPostMergeMarker removes the PostMergeMarker prefix (and surrounding
// whitespace) from a criterion, returning the underlying criterion text.
func StripPostMergeMarker(criterion string) string {
	body := stripACPrefix(criterion)
	if strings.HasPrefix(strings.ToLower(body), PostMergeMarker) {
		return strings.TrimSpace(body[len(PostMergeMarker):])
	}
	return strings.TrimSpace(criterion)
}

// matchesPostMergePattern reports whether a criterion's text describes post-merge
// verification, returning the matched pattern for diagnostics.
func matchesPostMergePattern(criterion string) (string, bool) {
	body := StripPostMergeMarker(criterion)
	for _, re := range postMergePatterns {
		if re.MatchString(body) {
			return re.String(), true
		}
	}
	return "", false
}

// LintAcceptanceCriteria flags acceptance criteria that describe post-merge
// verification but are not marked with the PostMergeMarker. A marked criterion
// passes regardless of its phrasing (the author has explicitly accepted it as a
// post-merge residual). The returned findings are the criteria an author must
// either rewrite to be diff-demonstrable or mark `post-merge:`.
func LintAcceptanceCriteria(criteria []string) []ACLintFinding {
	var findings []ACLintFinding
	for i, criterion := range criteria {
		if strings.TrimSpace(criterion) == "" {
			continue
		}
		if IsPostMergeMarked(criterion) {
			continue
		}
		if pattern, ok := matchesPostMergePattern(criterion); ok {
			findings = append(findings, ACLintFinding{
				Index:     i,
				Criterion: strings.TrimSpace(criterion),
				Pattern:   pattern,
			})
		}
	}
	return findings
}

// stripACPrefix removes leading markdown list / checkbox decoration ("- ",
// "* ", "- [ ] ", "- [x] ") so lint and marker detection operate on the
// criterion text itself.
func stripACPrefix(s string) string {
	s = strings.TrimSpace(s)
	for _, prefix := range []string{"- [ ]", "- [x]", "- [X]", "*", "-"} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimSpace(s[len(prefix):])
			break
		}
	}
	return s
}
