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

func TestDirectoryTrustPathIsTheDirectoryTheDialogNames(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"next line", []string{"Adding a new directory:", "", "/home/user/other-repo", "Yes, add it", "No, leave it out"}, "/home/user/other-repo"},
		{"same line", []string{"│ Moving to a new directory: /home/user/repo/wt │", "Yes, move here"}, "/home/user/repo/wt"},
		{"framed", []string{"│ Now in a new directory: │", "│ /srv/clone │"}, "/srv/clone"},
		{"permission", []string{"Bash command", "ls", "Do you want to proceed?"}, ""},
	} {
		if got := (Screen{Lines: tc.lines}).DirectoryTrustPath(); got != tc.want {
			t.Errorf("%s: DirectoryTrustPath = %q, want %q", tc.name, got, tc.want)
		}
	}
}
