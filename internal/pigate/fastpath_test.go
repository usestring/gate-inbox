package pigate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/store"
)

// fastPathDir is a working directory with the files the fast-path tests
// read, a subdirectory, and a link out of it.
func fastPathDir(t *testing.T) (cwd, other string) {
	t.Helper()
	cwd, other = groupDir(t)
	for path, text := range map[string]string{
		"sample.txt":    "one\nneedle\nthree\n",
		".env":          "KEY=secret\n",
		"sub/inner.txt": "inner\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(cwd, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, path), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(other, "secret.txt"), []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return cwd, other
}

// Proven-safe sed -n printing and the git and wrapper forms beside it run
// on the read-only fast path: no classifier is asked, and the call counts
// as a read. The env has no sandbox, so a read is only the fast path's --
// inside the working directory -- and anything outside it reaching the
// classifier is the classifier's ask.
func TestReadOnlyFastPathRunsProvenSafeForms(t *testing.T) {
	cwd, _ := fastPathDir(t)
	for _, command := range []string{
		"sed -n '1,2p' sample.txt",
		"sed -n '5p' sample.txt",
		"sed -n '/needle/p' sample.txt",
		"sed -n '$p' sample.txt",
		"sed -n '1~2p' sample.txt",
		"sed -n -e '1p' -e '2p' sample.txt",
		"sed -n -e '1,2p' sample.txt",
		"sed --quiet '1,2p' sample.txt",
		"sed -n '1,2p' sub/inner.txt",
		"sed -n '1,2p'",
		"cat sample.txt | sed -n '1,2p'",
		"git -C . status --short",
		"git -C sub status --short",
		"git -C ./sub status --short",
		"git -c color.ui=false status --short",
		"git -C . -c color.ui=false status --short",
		"git --no-pager status --short",
		"timeout 3 git status --short",
		"timeout 3s git status --short",
		"timeout -k 2 3 git status --short",
		"timeout --signal=KILL 3 git status --short",
		"time git status --short",
		"time -p git status --short",
		"nice git status --short",
		"nice -n 5 git status --short",
		"nice -5 git status --short",
		"timeout 3 nice git status --short",
		"timeout 3 sed -n '1,2p' sample.txt",
		"timeout 3 git -c color.ui=false status --short",
		"time timeout 3 git status --short",
		"cd sub && sed -n '1p' inner.txt",
		"sed -n '1,2p' sample.txt | head -3",
		"git status --short",
		"git ls-remote origin",
		"git ls-remote --heads --tags origin",
		"git -C . ls-remote .",
		"git ls-remote https://example.com/repo.git",
		"scontrol show job 12345",
		"scontrol show --oneliner node compute1",
	} {
		asked := 0
		d := Decide(groupEnv(t, false, []Rules{}, &asked), bashReq(cwd, command))
		if d.Decision != Allow || asked != 0 {
			t.Errorf("%q: %+v (classifier asked %d), want the fast path's allow", command, d, asked)
			continue
		}
		if len(d.OperationRules) != 1 || d.OperationRules[0] != store.PiReadOnly {
			t.Errorf("%q: operation rules %v, want read_only", command, d.OperationRules)
		}
	}
}

// A scancel naming one numeric job id, alone or beside a cd or an squeue
// listing, settles without the classifier and without a read-only
// operation rule: cancelling writes scheduler state, so it is not a read.
// Any other shape -- a signal, a second id, a name, an expansion, another
// command on the line -- stays with the classifier.
func TestScancelNumericIDSettlesAlone(t *testing.T) {
	cwd, _ := fastPathDir(t)
	for _, command := range []string{
		"scancel 12345",
		"cd sub && scancel 12345",
		"squeue && scancel 12345",
		"timeout 3 scancel 12345",
	} {
		asked := 0
		d := Decide(groupEnv(t, false, []Rules{}, &asked), bashReq(cwd, command))
		if d.Decision != Allow || asked != 0 {
			t.Errorf("%q: %+v (classifier asked %d), want a settled allow", command, d, asked)
			continue
		}
		if len(d.OperationRules) != 0 {
			t.Errorf("%q: operation rules %v, want none (a cancel is not a read)", command, d.OperationRules)
		}
		if !strings.Contains(d.Reason, "scancel") {
			t.Errorf("%q: reason %q, want it to name the scancel", command, d.Reason)
		}
	}
	for _, command := range []string{
		"scancel 12345 67890",
		"scancel --signal=KILL 12345",
		"scancel 12345 --signal=KILL",
		"scancel abc",
		"scancel +12345",
		"scancel",
		"scancel $JOBID",
		"scancel 12345 | head -1",
		"scancel 12345; rm -f sample.txt",
	} {
		asked := 0
		d := Decide(groupEnv(t, false, []Rules{}, &asked), bashReq(cwd, command))
		if d.Decision == Allow || asked != 1 {
			t.Errorf("%q: %+v (classifier asked %d), want the classifier's ask", command, d, asked)
		}
	}
}

// The known GitHub read stays a regression control: inside the sandbox a
// gh pr view is a remote read, allowed with no classifier question. A sed
// print outside the working directory is no remote read: inside the
// sandbox too it stays with the classifier, as it was before the fast
// path, because its scope is the working directory.
func TestFastPathKeepsTheGitHubRead(t *testing.T) {
	cwd, _ := fastPathDir(t)
	asked := 0
	d := Decide(groupEnv(t, true, []Rules{}, &asked), bashReq(cwd, "gh pr view 12 --json title,body"))
	if d.Decision != Allow || asked != 0 {
		t.Errorf("gh pr view: %+v (classifier asked %d), want allowed with no classifier", d, asked)
	}
	asked = 0
	d = Decide(groupEnv(t, true, []Rules{}, &asked), bashReq(cwd, "sed -n '1p' ../outside.txt"))
	if d.Decision == Allow || asked != 1 {
		t.Errorf("sed outside the working directory in the sandbox: %+v (classifier asked %d), want the classifier's", d, asked)
	}
}

// Forms that write, execute, read a protected file or leave the working
// directory do not take the fast path. Each goes where it went before --
// the danger list, the warn list or the classifier -- never to a free
// allow. Decisions are Ask when the classifier stub gives no verdict,
// Deny when the danger list names the call.
func TestReadOnlyFastPathLeavesUnsafeFormsToEarlierLayers(t *testing.T) {
	cwd, other := fastPathDir(t)
	for _, command := range []string{
		// sed that edits, writes or executes, or prints without proving -n p.
		"sed -i 's/one/1/' sample.txt",
		"sed -n 's/one/1/p' sample.txt",
		"sed -n 's/one/1/w out.txt' sample.txt",
		"sed -n '1w out.txt' sample.txt",
		"sed -n '1r other.txt' sample.txt",
		"sed -n '1e cat sample.txt' sample.txt",
		"sed -n '1,2d' sample.txt",
		"sed '1p' sample.txt",
		"sed -n -f script.sed sample.txt",
		"sed --in-place '1p' sample.txt",
		"sed -n '1,2p' > out.txt",
		"sed -n '1,2p' sample.txt > out.txt",
		// Protected files: the danger and warn lists still decide these.
		"sed -n '1p' .env",
		"sed -n '1p' ~/.ssh/id_rsa",
		"timeout 3 sed -n '1p' .env",
		// Outside the working directory, by path, parent step or link.
		"sed -n '1p' ../outside.txt",
		"sed -n '1p' /etc/passwd",
		"sed -n '1p' escape/secret.txt",
		"sed -n '1p' " + filepath.Join(other, "secret.txt"),
		// git pointed elsewhere, or made to run something.
		"git -C /tmp status --short",
		"git -C ../outside status --short",
		"git -c core.fsmonitor=/tmp/helper status --short",
		"git -c alias.status='!cat sample.txt' status --short",
		"git -c color.ui=evil status --short",
		"git --git-dir=/tmp/repo status --short",
		"git -C . -C sub status --short",
		"git ls-remote --upload-pack=id origin",
		"git ls-remote --upload-pack id origin",
		"git ls-remote ext::sh -c id",
		"scontrol update job 12345",
		// Wrappers in a form the parser cannot prove.
		"timeout git status --short",
		"timeout abc git status --short",
		"time -o out git status --short",
		"nice -o out git status --short",
		// Wrapped changes keep their earlier answers.
		"timeout 3 git push --force origin main",
		"timeout 3 git push origin main",
		"nice sed -i 's/one/1/' sample.txt",
	} {
		asked := 0
		d := Decide(groupEnv(t, false, []Rules{}, &asked), bashReq(cwd, command))
		if d.Decision == Allow {
			t.Errorf("%q: %+v, want no fast-path allow", command, d)
		}
	}
}

// A wrapped git read outside the sandbox is no exception to the rule that
// no git command is grouped there: it goes to the classifier whole.
func TestFastPathWrappedGitOutsideTheSandboxStillAsks(t *testing.T) {
	cwd, _ := fastPathDir(t)
	for _, command := range []string{
		"timeout 3 git status --short",
		"time git status --short",
		"nice git status --short",
		"git -C . status --short",
	} {
		asked := 0
		d := Decide(groupEnv(t, true, []Rules{}, &asked), outsideReq(cwd, command))
		if d.Decision == Allow || asked != 1 {
			t.Errorf("%q outside the sandbox: %+v (classifier asked %d), want the classifier's", command, d, asked)
		}
	}
}

// Documents the intended reading of a form agents name by its settings
// file: sed on a Claude settings path is the danger list's write shape,
// denied before anything else reads it.
func TestFastPathSedOnSettingsFileIsDenied(t *testing.T) {
	cwd, _ := fastPathDir(t)
	home := t.TempDir()
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	asked := 0
	env := groupEnv(t, false, []Rules{}, &asked)
	env.Home = home
	d := Decide(env, bashReq(cwd, "sed -n '1p' "+settings))
	if d.Decision != Deny {
		t.Errorf("sed on a settings file: %+v, want the danger list's deny", d)
	}
	if strings.Contains(d.Reason, "read-only") {
		t.Errorf("sed on a settings file: %+v, want no fast-path allow", d)
	}
}

// Through the Pi PreToolUse hook itself, with an isolated config holding
// no settings rules and no classifier token: every accepted form is
// allowed -- so no classifier call is needed -- and counted as read_only.
func TestHookRunsFastPathFormsWithoutAClassifierToken(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("GATE_INBOX_SKIP_PERMISSIONS", "")
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cwd, _ := fastPathDir(t)
	accepted := []string{
		"sed -n '1,2p' sample.txt",
		"git -C . status --short",
		"git -c color.ui=false status --short",
		"timeout 3 git status --short",
		"time git status --short",
		"nice git status --short",
		"gh pr view 12 --json title,body",
	}
	for _, command := range accepted {
		raw, err := json.Marshal(bashReq(cwd, command))
		if err != nil {
			t.Fatal(err)
		}
		var d Decision
		if err := json.Unmarshal([]byte(Hook(strings.NewReader(string(raw)), dir, "fixture", "", nowForTest)), &d); err != nil {
			t.Fatalf("%q: %v", command, err)
		}
		if d.Decision != Allow {
			t.Errorf("%q through the hook: %+v, want allow with no classifier token configured", command, d)
		}
	}
	for _, command := range []string{
		"sed -i 's/one/1/' sample.txt",
		"sed -n '1w out.txt' sample.txt",
		"sed -n '1p' .env",
		"sed -n '1p' ../outside.txt",
	} {
		raw, err := json.Marshal(bashReq(cwd, command))
		if err != nil {
			t.Fatal(err)
		}
		var d Decision
		if err := json.Unmarshal([]byte(Hook(strings.NewReader(string(raw)), dir, "fixture", "", nowForTest)), &d); err != nil {
			t.Fatalf("%q: %v", command, err)
		}
		if d.Decision == Allow {
			t.Errorf("%q through the hook: %+v, want no allow", command, d)
		}
	}
	counts, err := db.PiOperationRuleCounts()
	if err != nil {
		t.Fatal(err)
	}
	if counts[store.PiReadOnly] == 0 {
		t.Errorf("read_only counts %v, want the accepted forms counted", counts)
	}
}
