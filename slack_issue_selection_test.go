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

func TestParseSlackIssueSelectionsFinalMVPGrammar(t *testing.T) {
	t.Parallel()

	tests := []struct {
		text      string
		repo      string
		workspace string
		number    int
	}{
		{text: "start issue 614", number: 614},
		{text: "start 614", number: 614},
		{text: "start #614", number: 614},
		{text: "start smore#614", workspace: "smore", number: 614},
		{text: "start teslashibe/smore#614", repo: "teslashibe/smore", number: 614},
	}
	for _, tt := range tests {
		got := ParseSlackIssueSelections(tt.text)
		if len(got) != 1 {
			t.Fatalf("%q selections = %#v, want one", tt.text, got)
		}
		if got[0].Repo != tt.repo || got[0].Workspace != tt.workspace || got[0].Number != tt.number {
			t.Fatalf("%q selection = %#v", tt.text, got[0])
		}
	}
	if got := ParseSlackIssueSelections("random channel chatter about 614"); len(got) != 0 {
		t.Fatalf("random chatter selections = %#v, want none", got)
	}
}
