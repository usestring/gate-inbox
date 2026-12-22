package grant

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestMatchesAllowReadsSettingsRulesNarrowly(t *testing.T) {
	file := func(tool, path string) Call {
		return Call{Tool: tool, Input: map[string]any{"path": path}, Cwd: "/work/repo", Home: "/users/u"}
	}
	mcp := func(name string) Call { return Call{Tool: name, Input: map[string]any{}} }
	for _, c := range []struct {
		rule string
		call Call
		want bool
	}{
		{"Bash(git status)", bash("git status"), true},
		{"Bash(git push:*)", bash("git push origin x"), true},
		{"Bash(git push:*)", bash("git push origin x && rm -rf /"), false},
		{"Bash(git push:*)", bash("git pushx"), false},
		// A settings file may name a whole tool, which a grant may not.
		{"Bash", bash("anything at all"), true},
		{"Bash(*)", bash("anything at all"), true},
		{"Bash", Call{Tool: "Bash", Input: map[string]any{"command": "ls", "dangerouslyDisableSandbox": true}}, false},
		{"Bash(ls:*)", Call{Tool: "Bash", Input: map[string]any{"command": "ls", "dangerouslyDisableSandbox": true}}, false},
		{"Read", file("Grep", "/anywhere"), true},
		{"Edit", file("Write", "/anywhere"), true},
		{"Edit", file("Read", "/anywhere"), false},
		{"Read(./src/**)", file("Read", "src/a.go"), true},
		{"Read(./src/**)", file("Read", "docs/a.md"), false},
		{"mcp__gate-inbox", mcp("mcp__gate-inbox__report_status"), true},
		{"mcp__gate-inbox__*", mcp("mcp__gate-inbox__report_status"), true},
		{"mcp__gate-inbox", mcp("mcp__gate-inboxer__x"), false},
		{"mcp__gate-inbox__report_status", mcp("mcp__gate-inbox__report_status"), true},
		{"mcp__gate-inbox__report_status", mcp("mcp__gate-inbox__kill_session"), false},
		{"WebFetch(domain:example.com)", Call{Tool: "WebFetch", Input: map[string]any{"url": "https://example.com/a"}}, true},
		{"", bash("ls"), false},
		{"Bash(", bash("ls"), false},
	} {
		if got := MatchesAllow(c.rule, c.call); got != c.want {
			t.Errorf("MatchesAllow(%q, %s %v) = %v, want %v", c.rule, c.call.Tool, c.call.Input, got, c.want)
		}
	}
}

func TestMatchesDenyReadsSettingsRulesBroadly(t *testing.T) {
	for _, c := range []struct {
		rule string
		call Call
		want bool
	}{
		{"Bash(rm -rf:*)", bash("rm -rf build"), true},
		{"Bash(rm -rf:*)", bash("cd x && rm -rf y"), true},
		{"Bash(rm -rf:*)", bash("echo $(rm -rf y)"), true},
		{"Bash(rm -rf:*)", bash("FOO=1 rm -rf y"), true},
		{"Bash(rm -rf:*)", bash("ls | xargs echo; (rm -rf z)"), true},
		{"Bash(rm -rf:*)", bash("rm -r y"), false},
		{"Bash(git push --force:*)", bash("git push --force origin main"), true},
		{"Bash(git push --force:*)", bash("git push origin main"), false},
		// a wrapper runs the command it names, so a deny sees through it
		{"Bash(git push --force*)", bash("timeout 5 git push --force origin main"), true},
		{"Bash(git push --force*)", bash("nice -n 5 env A=1 git push --force"), true},
		{"Bash(git push --force*)", bash("command git push --force"), true},
		{"Bash(rm -rf *)", bash("ls | xargs rm -rf"), true},
		{"Bash(rm -rf *)", bash("timeout 9 nohup rm -rf build"), true},
		{"Bash(git push --force*)", bash("timeout 5 git push origin main"), false},
		{"Bash", bash("ls"), true},
		{"WebFetch", Call{Tool: "WebFetch", Input: map[string]any{"url": "https://x.test"}}, true},
		{"Read(~/.ssh/**)", Call{Tool: "Read", Input: map[string]any{"path": "~/.ssh/id_rsa"}, Home: "/users/u"}, true},
		{"Read(~/.ssh/**)", Call{Tool: "Read", Input: map[string]any{"path": "/users/u/notes"}, Home: "/users/u"}, false},
		// A /path rule is read from the root of the file it came from.
		{"Read(/secrets/**)", Call{Tool: "Read", Input: map[string]any{"path": "/work/repo/secrets/k"}, Cwd: "/work/repo", RuleBase: "/work/repo"}, true},
		{"Read(/secrets/**)", Call{Tool: "Read", Input: map[string]any{"path": "/work/repo/secrets/k"}, Cwd: "/work/repo"}, false},
	} {
		if got := MatchesDeny(c.rule, c.call); got != c.want {
			t.Errorf("MatchesDeny(%q, %s %v) = %v, want %v", c.rule, c.call.Tool, c.call.Input, got, c.want)
		}
	}
}

// A Bash rule whose one * ends it after a space also covers the command with
// nothing in that place, as Claude Code reads it: Bash(ls *) covers ls but not
// lsof, whether the command is read from its text or by what Parts reads it
// to run.
func TestBashRuleTrailingStarCoversTheBareCommand(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	part := func(command string) Call {
		t.Helper()
		parts, ok := Parts(Call{Tool: "Bash", Input: map[string]any{"command": command}, Cwd: dir})
		if !ok || len(parts) != 1 {
			t.Fatalf("Parts(%q) = %d parts, %v; want 1", command, len(parts), ok)
		}
		return parts[0]
	}
	for _, c := range []struct {
		rule, command string
		want          bool
	}{
		{"Bash(gate-inbox sessions *)", "gate-inbox sessions", true},
		{"Bash(gate-inbox sessions *)", "gate-inbox sessions --all", true},
		{"Bash(gate-inbox sessions *)", "gate-inbox sessionsx", false},
		{"Bash(gate-inbox sessions *)", "gate-inbox", false},
		{"Bash(ls *)", "ls", true},
		{"Bash(ls *)", "lsof", false},
		{"Bash(ls*)", "lsof", true},
		// only a rule's one * does
		{"Bash(* --help *)", "npm --help", false},
		{"Bash(* --help *)", "npm --help x", true},
		{"Bash(git push * main)", "git push origin main", true},
		{"Bash(git push * main)", "git push main", false},
	} {
		for _, call := range []Call{bash(c.command), part(c.command)} {
			if got := MatchesAllow(c.rule, call); got != c.want {
				t.Errorf("MatchesAllow(%q, %q, parsed %v) = %v, want %v", c.rule, c.command, call.Parsed != nil, got, c.want)
			}
		}
	}
	for _, c := range []struct {
		rule, command string
		want          bool
	}{
		{"Bash(rm -rf *)", "rm -rf", true},
		{"Bash(rm -rf *)", "cd x && rm -rf", true},
		{"Bash(git push --force *)", "timeout 5 git push --force", true},
		{"Bash(rm -rf *)", "rm -r", false},
	} {
		if got := MatchesDeny(c.rule, bash(c.command)); got != c.want {
			t.Errorf("MatchesDeny(%q, %q) = %v, want %v", c.rule, c.command, got, c.want)
		}
	}
}

func TestMatchesDenyNamesScriptsAsTheFilesTheyAre(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, real := root+"/home", root+"/real"
	proj := home + "/proj"
	for _, dir := range []string{real + "/bin", proj + "/tools"} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{real + "/bin/wipe", proj + "/tools/run.sh"} {
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(real+"/bin", home+"/bin"); err != nil {
		t.Fatal(err)
	}
	at := func(command string) Call {
		return Call{Tool: "Bash", Input: map[string]any{"command": command}, Cwd: proj, Home: home}
	}
	for _, c := range []struct {
		rule, command string
		want          bool
	}{
		// ~/bin is a link to real/bin, so each names the other's file.
		{"Bash(~/bin/wipe*)", real + "/bin/wipe --all", true},
		{"Bash(" + real + "/bin/wipe*)", "~/bin/wipe --all", true},
		{"Bash(" + real + "/bin/wipe*)", `"$HOME/bin/wipe"`, true},
		{"Bash(~/bin/wipe*)", "timeout 5 " + real + "/bin/wipe", true},
		// a cd moves where a relative path is read from
		{"Bash(./tools/run.sh*)", "cd tools && ./run.sh --x", true},
		{"Bash(bash ./tools/run.sh*)", "cd tools && bash run.sh", true},
		{"Bash(~/bin/wipe*)", "cd " + real + "/bin && ./wipe", true},
		// a line that moves HOME is read by its text alone
		{"Bash(~/bin/wipe*)", "HOME=/elsewhere; ~/bin/wipe", true},
		{"Bash(./tools/run.sh*)", "./tools/other.sh", false},
		{"Bash(~/bin/wipe*)", real + "/bin/other", false},
	} {
		if got := MatchesDeny(c.rule, at(c.command)); got != c.want {
			t.Errorf("MatchesDeny(%q, %q) = %v, want %v", c.rule, c.command, got, c.want)
		}
	}
}

func TestMatchesDenyReadsAPathUnderEitherSpelling(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// link is a second spelling of real, as /tmp is on macOS of the directory
	// it points to, and pointer is a link to the file secret.txt.
	real, link := root+"/real", root+"/link"
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{real + "/secret.txt", real + "/other.txt", root + "/elsewhere.txt"} {
		if err := os.WriteFile(file, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real+"/secret.txt", root+"/pointer"); err != nil {
		t.Fatal(err)
	}
	call := func(tool, key, path string) Call {
		return Call{Tool: tool, Input: map[string]any{key: path}, Cwd: root, Home: root}
	}
	for _, c := range []struct {
		rule string
		call Call
		want bool
	}{
		// A rule written for either spelling denies the file under both.
		{"Read(/" + link + "/secret.txt)", call("Read", "file_path", link+"/secret.txt"), true},
		{"Read(/" + link + "/secret.txt)", call("Read", "file_path", real+"/secret.txt"), true},
		{"Edit(/" + real + "/secret.txt)", call("Edit", "file_path", real+"/secret.txt"), true},
		{"Edit(/" + real + "/secret.txt)", call("Edit", "file_path", link+"/secret.txt"), true},
		{"Read(/" + link + "/**)", call("Read", "file_path", real+"/secret.txt"), true},
		// A new file is reached through the directories that already exist.
		{"Edit(/" + real + "/**)", call("Write", "file_path", link+"/new.txt"), true},
		{"Edit(/" + link + "/**)", call("Write", "file_path", real+"/new.txt"), true},
		// A link to a denied file is denied.
		{"Read(/" + real + "/secret.txt)", call("Read", "file_path", root+"/pointer"), true},
		// A search of a denied directory is denied under either spelling.
		{"Read(/" + link + "/**)", call("Grep", "path", real), true},
		{"Read(/" + real + "/**)", call("Glob", "path", link), true},
		{"Read(/" + link + "/**)", Call{Tool: "Glob", Input: map[string]any{"path": real, "pattern": "../**"}, Cwd: root}, true},
		// Only the file the rule names is denied, and a search above it is not.
		{"Read(/" + link + "/secret.txt)", call("Read", "file_path", real+"/other.txt"), false},
		{"Read(/" + real + "/**)", call("Read", "file_path", root+"/elsewhere.txt"), false},
		{"Read(/" + link + "/**)", call("Grep", "path", root), false},
		{"Edit(/" + real + "/secret.txt)", call("Read", "file_path", link+"/secret.txt"), false},
	} {
		if got := MatchesDeny(c.rule, c.call); got != c.want {
			t.Errorf("MatchesDeny(%q, %s %v) = %v, want %v", c.rule, c.call.Tool, c.call.Input, got, c.want)
		}
	}
	// An allow rule still needs the path and the file it reaches to match.
	for _, c := range []struct {
		rule string
		call Call
	}{
		{"Read(/" + link + "/**)", call("Read", "file_path", real+"/secret.txt")},
		{"Read(/" + root + "/*)", call("Read", "file_path", root+"/pointer")},
	} {
		if MatchesAllow(c.rule, c.call) {
			t.Errorf("MatchesAllow(%q, %s %v) = true, want false", c.rule, c.call.Tool, c.call.Input)
		}
	}
}

func TestCommandsSplitsEveryCommandALineRuns(t *testing.T) {
	got := Commands("A=1 B=2 make test && git push | tee x; echo `id` $(whoami)")
	want := []string{"make test", "git push", "tee x", "echo", "id", "whoami"}
	if !slices.Equal(got, want) {
		t.Fatalf("Commands = %q, want %q", got, want)
	}
}
