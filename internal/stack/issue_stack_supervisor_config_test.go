package stack

import "testing"

// TestSafeIssueStackPausedResumeAuthNotResumed covers #212: a provider
// auth/quota exhaustion pause must NOT auto-resume (it needs an operator re-auth,
// not another worker restart), even though its message contains "quota" which
// otherwise reads as a resumable rate-limit signal.
func TestSafeIssueStackPausedResumeAuthNotResumed(t *testing.T) {
	authMsg := "code run provider auth/quota exhausted for issue #1614 (pipeline p-1) — " +
		"re-authenticate the provider CLI and resume (agent-mcp-worker -pipeline p-1 -resume): " +
		"agent: provider auth/quota exhausted: claude: not logged in"

	cases := []struct {
		name string
		st   *PipelineState
		want bool
	}{
		{"nil", nil, false},
		{"auth-exhausted pause is not auto-resumed", &PipelineState{Status: PipelineStatusPaused, Stage: "code", Error: authMsg}, false},
		{"plain rate-limit pause still auto-resumes", &PipelineState{Status: PipelineStatusPaused, Stage: "code", Error: "code run rate-limited: 429 too many requests"}, true},
		{"session-limit quota pause still auto-resumes", &PipelineState{Status: PipelineStatusPaused, Stage: "code", Error: "code run session-limited; resets in ~3h: usage limit quota"}, true},
		{"manual pause is not auto-resumed", &PipelineState{Status: PipelineStatusPaused, Stage: "review", Error: "manual review required"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := safeIssueStackPausedResume(tc.st); got != tc.want {
				t.Fatalf("safeIssueStackPausedResume = %v, want %v", got, tc.want)
			}
		})
	}
}
