package dialog

import "testing"

func TestDirectoryTrustNamesClaudesAddDirectoryDialog(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  bool
	}{
		{"adding", []string{"Adding a new directory:", "/home/user/repo/worktrees/feature",
			"This session hasn't worked here before. Is this a directory you created or one you trust?",
			"Yes, add it", "No, leave it out"}, true},
		{"moving", []string{"Moving to a new directory:", "/home/user/repo/worktrees/feature", "Yes, move here", "No, stay put"}, true},
		{"workspace trust", []string{"Accessing workspace:", "/home/user/repo", "No, exit", "Yes, I trust this folder"}, false},
		{"permission", []string{"Bash command", "ls", "Do you want to proceed?", "Yes", "No"}, false},
	} {
		if got := (Screen{Lines: tc.lines}).DirectoryTrust(); got != tc.want {
			t.Errorf("%s: DirectoryTrust = %v, want %v", tc.name, got, tc.want)
		}
	}
}
