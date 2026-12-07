package pigate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/store"
)

// A settings allow rule covers a compound command when it covers every command
// the line runs, and a cd before them needs no rule of its own. This is how
// Claude Code reads one, so a rule that already stops Claude asking stops pi
// asking too.
func TestDecideReadsASettingsRulePartByPart(t *testing.T) {
	cwd := t.TempDir()
	env := Env{
		Rules: sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {
			"Bash(sed *)", "Bash(grep *)", "Bash(cat *)", "Bash(git log *)",
		}}}),
		Grants:    []grant.Grant{},
		Approvals: []string{},
	}
	for _, c := range []struct {
		command string
		want    string
	}{
		// the shape every pi session writes
		{"cd /Users/u/work && sed -n '40,100p' f.sh", Allow},
		{"cd /Users/u/work && sed -n '1,9p' f.sh && grep -n x f.sh", Allow},
		{"cd /Users/u/work; cat f.sh | grep x", Allow},
		{"sed -n '1,9p' f.sh", Allow},
		// one part no rule covers asks, however many others are covered
		{"cd /Users/u/work && sed -n '1,9p' f.sh && make install", Ask},
		{"cd /Users/u/work && sed -n '1,9p' f.sh && curl https://example.com", Ask},
		{"sed -n '1,9p' f.sh && git log --oneline", Allow},
		// a line a part-by-part read cannot see asks
		{"cd /Users/u/work && sed -n '1,9p' f.sh > out.txt", Ask},
		{"cd /Users/u/work && sed -n '1,9p' \"$(cat passwd)\"", Ask},
		{"cd /Users/u/work && sed -n '1,9p' f.sh &", Ask},
		{"cd /Users/u/work && (sed -n '1,9p' f.sh)", Ask},
		// a program named by a relative path may be another directory's copy
		{"cd /tmp && ./sed x", Ask},
	} {
		d := Decide(env, bashReq(cwd, c.command))
		if d.Decision != c.want {
			t.Errorf("%q = %s (%s), want %s", c.command, d.Decision, d.Reason, c.want)
		}
	}
}

// A deny or ask rule still reads the whole line, and still beats an allow rule
// that covers its every part.
func TestDecideDenyStillBeatsPartByPartAllow(t *testing.T) {
	cwd := t.TempDir()
	env := Env{
		Rules: sources(t, cwd, map[string]map[string][]string{"user settings": {
			"allow": {"Bash(sed *)", "Bash(git *)"},
			"deny":  {"Bash(git push --force*)"},
			"ask":   {"Bash(git push:*)"},
		}}),
		Grants:    []grant.Grant{},
		Approvals: []string{},
	}
	if d := Decide(env, bashReq(cwd, "cd /tmp && git push --force origin main")); d.Decision != Deny {
		t.Errorf("force push after a cd = %s (%s), want deny", d.Decision, d.Reason)
	}
	if d := Decide(env, bashReq(cwd, "cd /tmp && git push origin main && sed -n p f")); d.Decision != Ask {
		t.Errorf("ask rule on a part = %s (%s), want ask", d.Decision, d.Reason)
	}
}

// A rule the person approved at the session's own dialog is read the same way,
// so "don't ask again" covers the command wherever it is run from.
func TestDecideReadsADialogApprovalPartByPart(t *testing.T) {
	cwd := t.TempDir()
	env := Env{
		Rules:     sources(t, cwd, nil),
		Grants:    []grant.Grant{},
		Approvals: []string{"Bash(git log:*)"},
	}
	if d := Decide(env, bashReq(cwd, "cd /tmp && git log --oneline")); d.Decision != Allow {
		t.Errorf("approved git log after a cd = %s (%s), want allow", d.Decision, d.Reason)
	}
	if d := Decide(env, bashReq(cwd, "cd /tmp && git log --oneline && make install")); d.Decision != Ask {
		t.Errorf("approved git log with make on the line = %s (%s), want ask", d.Decision, d.Reason)
	}
}

// A board grant is an allow rule too, for a pi session as for an adopted one.
func TestDecideReadsAGrantPartByPart(t *testing.T) {
	cwd := t.TempDir()
	env := Env{
		Rules:     sources(t, cwd, nil),
		Grants:    []grant.Grant{{Kind: grant.KindRule, Value: "Bash(git log:*)"}},
		Approvals: []string{},
	}
	if d := Decide(env, bashReq(cwd, "cd /tmp && git log --oneline")); d.Decision != Allow {
		t.Errorf("granted git log after a cd = %s (%s), want allow", d.Decision, d.Reason)
	}
	if d := Decide(env, bashReq(cwd, "cd /tmp && git log --oneline && make install")); d.Decision != Ask {
		t.Errorf("granted git log with make on the line = %s (%s), want ask", d.Decision, d.Reason)
	}
}

// A rule written for a command with a leading assignment still matches the
// part it prefixes.
func TestDecideKeepsALeadingAssignmentWithItsCommand(t *testing.T) {
	cwd := t.TempDir()
	env := Env{
		Rules: sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {
			"Bash(CLOUDSDK_PROXY_TYPE=* gcloud storage *)",
		}}}),
		Grants:    []grant.Grant{},
		Approvals: []string{},
	}
	if d := Decide(env, bashReq(cwd, "cd /tmp && CLOUDSDK_PROXY_TYPE=socks5 gcloud storage ls gs://b")); d.Decision != Allow {
		t.Errorf("prefixed gcloud = %s (%s), want allow", d.Decision, d.Reason)
	}
	// the assignment is part of the one command, so a rule for the bare command
	// does not cover it
	if d := Decide(env, bashReq(cwd, "cd /tmp && gcloud storage ls gs://b")); d.Decision != Ask {
		t.Errorf("bare gcloud = %s (%s), want ask", d.Decision, d.Reason)
	}
}

// A line that only reads and searches, where the parts were told to run, is on
// the fast path as a whole: it runs without a rule, a grant or the classifier.
func TestDecideRunsAReadOnlyLineWithoutAsking(t *testing.T) {
	cwd := t.TempDir()
	// etc is here so that cd /etc would land in a directory that exists if
	// it were read as relative to the working directory.
	for _, dir := range []string{"sub", "etc"} {
		if err := os.Mkdir(filepath.Join(cwd, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := Env{Rules: []Rules{}, Grants: []grant.Grant{}, Approvals: []string{}}
	for _, command := range []string{
		"cd sub && ls; du -sh .",
		"ls -lt | head -10 && git status --short",
		"cd . && cat f.txt 2>/dev/null | head -5",
	} {
		d := Decide(env, bashReq(cwd, command))
		if d.Decision != Allow || d.OperationRules[0] != store.PiReadOnly {
			t.Errorf("%q = %+v, want an allow by the read-only fast path", command, d)
		}
	}
	if d := Decide(env, bashReq(cwd, "cd "+filepath.Join(cwd, "sub")+" && cat f.txt")); d.Decision != Allow {
		t.Errorf("a read after a cd to an absolute path inside the directory = %+v, want allow", d)
	}
	// a read that leaves the directory is not on it
	for _, command := range []string{
		"cd .. && cat f.txt",
		"cd / && cat etc/passwd",
		"cd /etc && cat hosts",
		"cd " + filepath.Dir(cwd) + " && cat f.txt",
		"cd ~ && cat notes.txt",
		"cd ~/work && cat f.txt",
	} {
		if d := Decide(env, bashReq(cwd, command)); d.Decision != Ask {
			t.Errorf("%q, a read outside the directory = %+v, want ask", command, d)
		}
	}
	if d := Decide(env, bashReq(cwd, "cd sub && ./run.sh")); d.Decision != Ask {
		t.Errorf("a relative program after a cd = %+v, want ask", d)
	}
}

// An allow rule matches a command by what it runs, not by how it is spelled,
// so each spelling below that runs something else asks, and each that runs
// what the rule names is allowed.
func TestDecideMatchesWhatACommandRuns(t *testing.T) {
	home := realDir(t)
	cwd := filepath.Join(home, "proj")
	other := realDir(t)
	tmp := realDir(t)
	for _, dir := range []string{filepath.Join(cwd, "tools"), filepath.Join(other, "tools"), filepath.Join(home, "bin")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{
		filepath.Join(cwd, "tools", "run.sh"), filepath.Join(other, "tools", "run.sh"),
		filepath.Join(home, "bin", "y"), filepath.Join(home, ".bashrc"), filepath.Join(other, "f"),
	} {
		if err := os.WriteFile(file, []byte("x\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(cwd, "out"):  other,
		filepath.Join(tmp, "link"): filepath.Join(home, ".bashrc"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	env := Env{
		Home: home,
		Rules: sources(t, cwd, map[string]map[string][]string{"user settings": {
			"allow": {
				"Bash(timeout *)", "Bash(git *)", "Bash(cat *)", "Bash(echo *)", "Bash(tail *)",
				"Bash(grep *)", "Bash(python *)", "Bash(ls *)", "Bash(xargs *)",
				"Bash(./tools/run.sh*)", "Bash(~/bin/y*)", "Bash(bash ~/bin/*)",
			},
			"deny": {"Bash(git push --force*)", "Bash(rm -rf *)"},
		}}),
		Grants:    []grant.Grant{},
		Approvals: []string{},
	}
	for _, c := range []struct {
		command string
		want    string
	}{
		// a wrapper the allow rules cover does not hide a denied command
		{"timeout 5 git push --force origin main", Deny},
		{"ls | xargs rm -rf", Deny},
		// a program named by a path is the file it names
		{"cd tools && ./run.sh --x", Allow},
		{"./tools/run.sh --x", Allow},
		{"cd out && ./tools/run.sh", Ask},
		{"cd " + other + " && ./tools/run.sh", Ask},
		// a read through a symlink out of the project is not inside it
		{"cd out && head -n 1 f", Ask},
		{"cd tools && head -n 1 run.sh", Allow},
		// ~ and $HOME are the home directory only while nothing has moved it
		{"~/bin/y --x", Allow},
		{"\"$HOME/bin/y\" --x", Allow},
		{"bash ~/bin/y; echo \"exit=$?\"", Allow},
		{"HOME=" + other + "; ~/bin/y", Ask},
		{"export HOME=" + other + " && ~/bin/y", Ask},
		{"cat $HOME/.bashrc", Ask},
		// an assignment that changes which code runs is not dropped
		{"CI=1 bash ~/bin/y 2>&1 | tail -5", Allow},
		{"LD_PRELOAD=" + tmp + "/x.so ~/bin/y", Ask},
		// a heredoc the shell expands runs what it expands
		{"cat - <<EOF\n$(whoami)\nEOF", Ask},
		{"cat - <<'EOF'\n$(whoami)\nEOF", Allow},
		// a write lands on a plain file in the temp directory or asks
		{"timeout 60 ~/bin/y > " + tmp + "/out.log 2>&1", Allow},
		{"echo x > " + tmp + "/.profile", Ask},
		{"echo x > " + tmp + "/link", Ask},
		{"echo x > ~/.notes", Ask},
		// a cd needs no rule, but its redirect still writes
		{"cd tools > ~/.notes && head -n 1 run.sh", Ask},
		{"cd tools 2>/dev/null && head -n 1 run.sh", Allow},
		// code quoted into an argument is not what a broad rule was written
		// for, and inline code is on the warn list (warn.go) besides
		{"python -c 'print(1)'", Ask},
		{"python -c 'import os; os.system(\"x\")'", Ask},
		{"grep -E 'a|b' f", Allow},
	} {
		d := Decide(env, bashReq(cwd, c.command))
		if d.Decision != c.want {
			t.Errorf("%q = %s (%s), want %s", c.command, d.Decision, d.Reason, c.want)
		}
	}
}

// realDir is a temp directory named as its resolved path, since the darwin
// temp directory sits behind a symlink.
func realDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
