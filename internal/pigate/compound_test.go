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
