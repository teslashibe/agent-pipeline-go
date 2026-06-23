package pipeline

import "testing"

func TestParseSlackIssueSelections(t *testing.T) {
	t.Parallel()

	got := ParseSlackIssueSelections("ok lets start issue 5 and issue 7 plus smore#614 and teslashibe/verum#9")
	if len(got) != 4 {
		t.Fatalf("selections = %#v", got)
	}
	if got[0].Number != 5 || got[1].Number != 7 {
		t.Fatalf("bare selections = %#v", got)
	}
	if got[2].Workspace != "smore" || got[2].Number != 614 {
		t.Fatalf("workspace selection = %#v", got[2])
	}
	if got[3].Repo != "teslashibe/verum" || got[3].Number != 9 {
		t.Fatalf("repo selection = %#v", got[3])
	}
}
