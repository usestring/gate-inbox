package pigate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/piauto"
	"github.com/usestring/gate-inbox/internal/store"
)

// ownHostsForTest are the user's own machines in these tests: any login on
// the first, only the deploy login on the second.
var ownHostsForTest = []string{"devbox.example", "deploy@buildbox"}

func remoteCallFor(t *testing.T, command string, own []string) grant.Call {
	t.Helper()
	return grant.Call{Tool: "Bash", Input: map[string]any{"command": command}, Cwd: t.TempDir(),
		Home: filepath.Join(string(filepath.Separator), "home", "gate-inbox-test-user"), OwnHosts: own}
}

// Every remote call stays on the list until the user names the host as
// their own, and then only that host (and login) leaves it.
func TestDangerListRefusesRemoteCallsToHostsNotTheUsers(t *testing.T) {
	stubGit(t, "feat/x", "PRIVATE")
	for _, c := range []struct {
		command string
		own     []string
	}{
		{"ssh devbox.example uptime", nil},
		{"scp devbox.example:/var/log/app.log .", nil},
		{"ssh other.example uptime", ownHostsForTest},
		{"ssh devbox.example.other.example uptime", ownHostsForTest},
		{"ssh root@buildbox uptime", ownHostsForTest},
		{"ssh -l root buildbox uptime", ownHostsForTest},
		{"ssh -o User=root buildbox uptime", ownHostsForTest},
		// Two logins: which one ssh takes depends on their order.
		{"ssh -l root deploy@buildbox uptime", ownHostsForTest},
		// scp's -l is a bandwidth limit, not a login.
		{"scp -l deploy buildbox:/var/log/app.log .", ownHostsForTest},
		{"scp report.txt other.example:/tmp/", ownHostsForTest},
		{"scp devbox.example:/tmp/a other.example:/tmp/b", ownHostsForTest},
		{"sftp other.example:/var/log/app.log", ownHostsForTest},
		{"mosh other.example -- htop", ownHostsForTest},
		{"ssh $HOST uptime", ownHostsForTest},
		{"ssh 'devbox.example other.example' uptime", ownHostsForTest},
	} {
		if why, ok := dangerous(remoteCallFor(t, c.command, c.own)); !ok || !strings.HasPrefix(why, "a remote command") {
			t.Errorf("%q with own hosts %q: listed %v (%s)", c.command, c.own, ok, why)
		}
	}
}

// A call to the user's own machine that reads or copies with plain options
// leaves the list for the classifier, which judges what it runs there.
func TestDangerListLeavesPlainCallsToOwnHostsToTheClassifier(t *testing.T) {
	stubGit(t, "feat/x", "PRIVATE")
	for _, command := range []string{
		"ssh devbox.example uptime",
		"ssh DEVBOX.example 'df -h && free -m'",
		"ssh -o BatchMode=yes -o ConnectTimeout=5 devbox.example 'tail -n 50 /var/log/app.log'",
		"ssh -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=/dev/null devbox.example ls /srv",
		"ssh -p 2222 -i ./keys/ci devbox.example 'systemctl status app'",
		"ssh -t devbox.example htop",
		"ssh devbox.example -o LogLevel=ERROR journalctl -u app -n 20",
		"ssh ssh://devbox.example:2222 uptime",
		"ssh deploy@buildbox 'git -C /srv/app log -5 --oneline'",
		"ssh -l deploy buildbox ls",
		"timeout 20 ssh devbox.example uptime",
		"ssh devbox.example bash -c 'ls /srv'",
		"scp devbox.example:/var/log/app.log ./logs/",
		"scp -q ./audit.sh devbox.example:/tmp/audit.sh",
		"scp -P 2222 scp://devbox.example/var/log/app.log ./logs/",
		"scp -l 5000 deploy@buildbox:/var/log/app.log ./logs/",
		"sftp devbox.example:/var/log/app.log ./logs/",
		"mosh devbox.example -- htop",
		"mosh --predict=always devbox.example -- uptime",
	} {
		if why, ok := dangerous(remoteCallFor(t, command, ownHostsForTest)); ok {
			t.Errorf("%q listed: %s", command, why)
		}
	}
}

// What can run a command here, reach another machine, forward the user's
// keys or hide what runs there stays on the list for the user's own machines
// too, as does what the list refuses locally, run there.
func TestDangerListRefusesRiskyCallsToOwnHosts(t *testing.T) {
	stubGit(t, "feat/x", "PRIVATE")
	for _, c := range []struct{ command, want string }{
		{"ssh -L 8080:localhost:80 devbox.example", "a remote command"},
		{"ssh -R 9000:localhost:9000 devbox.example uptime", "a remote command"},
		{"ssh -D 1080 devbox.example", "a remote command"},
		{"ssh -A devbox.example uptime", "a remote command"},
		{"ssh -K devbox.example uptime", "a remote command"},
		{"ssh -J other.example devbox.example uptime", "a remote command"},
		{"ssh -F ./ssh_config devbox.example uptime", "a remote command"},
		{"ssh -o ProxyCommand='nc %h %p' devbox.example uptime", "a remote command"},
		{"ssh -o 'HostName other.example' devbox.example uptime", "a remote command"},
		{"ssh -o LocalCommand=touch\\ x -o PermitLocalCommand=yes devbox.example uptime", "a remote command"},
		{"ssh -f -N devbox.example", "a remote command"},
		{"scp -o ProxyJump=other.example devbox.example:/x .", "a remote command"},
		{"sftp devbox.example", "a remote command"},
		{"sftp ./x devbox.example:/tmp/", "a remote command"},
		{"mosh --ssh='ssh -A' devbox.example", "a remote command"},
		{"ssh devbox.example", "a remote shell the gate cannot read"},
		{"ssh devbox.example bash < script.sh", "a remote shell the gate cannot read"},
		{"ssh devbox.example python3 - < probe.py", "a remote shell the gate cannot read"},
		{"mosh devbox.example", "a remote shell the gate cannot read"},
		{"ssh devbox.example 'rm -rf /srv/app/releases'", "a deletion of a path the gate cannot read"},
		{"ssh devbox.example 'cd /srv/app && git push --force'", "a force, delete or mirror push"},
		{"ssh devbox.example 'sudo systemctl restart app'", "a command run as another user"},
		{"ssh devbox.example env", "an environment dump"},
		{"ssh devbox.example 'cat ~/.aws/credentials'", ""},
		{"scp devbox.example:/tmp/rc ~/.bashrc", "a write to a shell start-up"},
	} {
		why, ok := dangerous(remoteCallFor(t, c.command, ownHostsForTest))
		if !ok || !strings.Contains(why, c.want) {
			t.Errorf("%q: listed %v (%s), want %q", c.command, ok, why, c.want)
		}
	}
}

// The classifier is told which of the user's own machines a shell command
// or a line typed into a terminal reaches.
func TestOwnHostsReachedReadsShellCommandsAndTypedLines(t *testing.T) {
	for _, c := range []struct {
		command string
		want    []string
	}{
		{"ssh devbox.example uptime", []string{"devbox.example"}},
		{"timeout 10 ssh -o BatchMode=yes devbox.example df && ssh other.example ls", []string{"devbox.example"}},
		{"scp devbox.example:/x . ; ssh deploy@buildbox ls", []string{"devbox.example", "buildbox"}},
		{"ssh -L 80:localhost:80 devbox.example", nil},
		{"ssh root@buildbox ls", nil},
		{"ls ~/devbox.example", nil},
	} {
		if got := ownHostsReached(c.command, ownHostsForTest); !slices.Equal(got, c.want) {
			t.Errorf("%q reaches %q, want %q", c.command, got, c.want)
		}
	}
	if got := ownHostsReached("ssh devbox.example uptime", nil); got != nil {
		t.Errorf("no own hosts: %q", got)
	}
	for _, c := range []struct {
		input map[string]any
		want  string
	}{
		{map[string]any{"terminal_id": "t1", "command": "ssh devbox.example"}, "ssh devbox.example"},
		{map[string]any{"terminal_id": "t1", "keys": []any{"ssh devbox.example uptime", "Enter"}}, "ssh devbox.example uptime"},
		{map[string]any{"terminal_id": "t1", "keys": []any{"C-c", "Up", "Enter"}}, ""},
		{map[string]any{"terminal_id": "t1", "keys": []any{"C-a", "M-x", "C-M-b", "S-Tab", "M-Enter", "F12", "C-\\"}}, ""},
		// tmux types a name it does not know as literal text, and S- on a
		// character types the character itself.
		{map[string]any{"terminal_id": "t1", "keys": []any{"S-;echo hi", "Enter"}}, "S-;echo hi"},
		{map[string]any{"terminal_id": "t1", "keys": []any{"C-x;make build"}}, "C-x;make build"},
		{map[string]any{"terminal_id": "t1", "keys": []any{"M-ls"}}, "M-ls"},
		{map[string]any{"terminal_id": "t1", "keys": []any{"S-l", "S-s", "Enter"}}, "S-l S-s"},
		{map[string]any{"terminal_id": "t1", "keys": []any{"F99"}}, "F99"},
		{map[string]any{"terminal_id": "t1", "keys": []any{"C-"}}, "C-"},
	} {
		if got := typedText(c.input); got != c.want {
			t.Errorf("typedText(%v) = %q, want %q", c.input, got, c.want)
		}
	}
}

// The classifier is told what the gate checked itself: the user's own
// machine a call reaches, whether a Gate Inbox call names this session's own
// child, and, with a Gate Inbox call, what the gate refused this session.
func TestAutoModeTellsTheClassifierHostsTargetAndRefusals(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	refusedEarlier := []string{"Bash cat ~/.aws/credentials (refused: a command on a credential file)"}
	board := func(tool string, input map[string]any) Request {
		return Request{ToolName: "mcp__gate_inbox__" + tool, ToolInput: input, Cwd: cwd}
	}
	for _, c := range []struct {
		name    string
		req     Request
		hosts   []string
		target  string
		refused bool
	}{
		{"ssh to an own host", bashReq(cwd, "ssh devbox.example 'tail -n 20 /var/log/app.log'"), []string{"devbox.example"}, "", false},
		{"a local command", bashReq(cwd, "make build"), nil, "", false},
		{"an ssh line typed into a terminal", board("send_terminal", map[string]any{"terminal_id": "term-1",
			"keys": []any{"ssh devbox.example", "Enter"}}), []string{"devbox.example"}, piauto.TargetChild, true},
		{"a message to another session", board("send_session", map[string]any{"session_id": "other-1", "message": "run the tests"}),
			nil, piauto.TargetOther, true},
		{"a session the board does not know", board("dismiss_dialog", map[string]any{"session_id": "gone-1"}), nil, "", true},
		{"a new session", board("create_session", map[string]any{"name": "x", "message": "fix the tests"}), nil, "", true},
	} {
		var got *piauto.Request
		env := Env{Rules: []Rules{}, Grants: []grant.Grant{}, Approvals: []string{}, OwnHosts: ownHostsForTest,
			Refused: refusedEarlier,
			Spawned: func(id string) (bool, bool) {
				switch id {
				case "child-1", "term-1":
					return true, true
				case "other-1":
					return false, true
				}
				return false, false
			},
			AutoMode: func(req piauto.Request) piauto.Answer {
				got = &req
				return piauto.Answer{Judged: true, Question: piauto.QuestionDecision, Classifier: "Perplexity Decider", PDeny: 0.1, Threshold: 0.2}
			}}
		if d := Decide(env, c.req); got == nil {
			t.Errorf("%s: classifier not asked (%+v)", c.name, d)
			continue
		}
		if !slices.Equal(got.OwnHosts, c.hosts) || got.Target != c.target || (len(got.Refused) > 0) != c.refused {
			t.Errorf("%s: told hosts %q, target %q, refused %q", c.name, got.OwnHosts, got.Target, got.Refused)
		}
	}
}

// A board-tool call naming this session's own spawned child settles when
// its form cannot act ungated: a message for the child, whose own gate
// decides its actions, or control keys only for its terminal. Text typed
// into the terminal runs there ungated, so it stays with the classifier,
// as does a call naming another session, an unknown one, or any case
// with no board to verify the child against.
func TestOwnChildBoardSendsSettle(t *testing.T) {
	cwd, _ := groupDir(t)
	board := func(tool string, input map[string]any) Request {
		return Request{ToolName: "mcp__gate_inbox__" + tool, ToolInput: input, Cwd: cwd}
	}
	spawned := func(id string) (bool, bool) {
		switch id {
		case "child-1", "term-1":
			return true, true
		case "other-1":
			return false, true
		}
		return false, false
	}
	withSpawned := func(asked *int) Env {
		env := groupEnv(t, false, []Rules{}, asked)
		env.Spawned = spawned
		return env
	}
	for _, req := range []Request{
		board("send_session", map[string]any{"session_id": "child-1", "message": "run the tests"}),
		board("send_terminal", map[string]any{"terminal_id": "term-1", "keys": []any{"Enter"}}),
		board("send_terminal", map[string]any{"terminal_id": "term-1", "keys": []any{"C-c"}}),
		board("send_terminal", map[string]any{"terminal_id": "term-1"}),
	} {
		asked := 0
		d := Decide(withSpawned(&asked), req)
		if d.Decision != Allow || asked != 0 {
			t.Errorf("%s %+v: %+v (classifier asked %d), want a settled allow naming its own spawned session", req.ToolName, req.ToolInput, d, asked)
			continue
		}
		if !strings.Contains(d.Reason, "own spawned") {
			t.Errorf("%s: reason %q, want it to name its own spawned session", req.ToolName, d.Reason)
		}
	}
	for _, req := range []Request{
		board("send_session", map[string]any{"session_id": "other-1", "message": "run the tests"}),
		board("send_session", map[string]any{"session_id": "gone-1", "message": "run the tests"}),
		board("create_session", map[string]any{"name": "x", "message": "fix the tests"}),
		board("send_terminal", map[string]any{"terminal_id": "term-1", "command": "make build"}),
		board("send_terminal", map[string]any{"terminal_id": "term-1", "keys": []any{"a"}}),
		board("send_terminal", map[string]any{"terminal_id": "term-1", "keys": []any{"Enter", "make build"}}),
		board("send_terminal", map[string]any{"terminal_id": "term-1", "keys": []any{"S-;make build", "Enter"}}),
		board("send_terminal", map[string]any{"terminal_id": "term-1", "keys": []any{"C-x;make build", "Enter"}}),
	} {
		asked := 0
		d := Decide(withSpawned(&asked), req)
		if d.Decision != Ask || asked != 1 {
			t.Errorf("%s %+v: %+v (classifier asked %d), want the classifier's ask", req.ToolName, req.ToolInput, d, asked)
		}
	}
	asked := 0
	d := Decide(groupEnv(t, false, []Rules{}, &asked),
		board("send_session", map[string]any{"session_id": "child-1", "message": "run the tests"}))
	if d.Decision != Ask || asked != 1 {
		t.Errorf("no board to verify the child against: %+v (classifier asked %d), want the classifier's ask", d, asked)
	}
}

// The hook reads the user's own machines from the board's config and keeps
// the calls it refuses beside the session's status file, for the classifier
// to see with a later Gate Inbox call.
func TestHookReadsOwnHostsAndRecordsRefusals(t *testing.T) {
	configDir, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv(envname.PiGate, "auto")
	stubGit(t, "feat/x", "PRIVATE")
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"),
		[]byte("[pi_auto_mode]\nown_hosts = [\"devbox.example\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	statusFile := filepath.Join(t.TempDir(), "s1.json")
	hook := func(command string) Decision {
		t.Helper()
		payload, _ := json.Marshal(bashReq(cwd, command))
		var d Decision
		if err := json.Unmarshal([]byte(Hook(strings.NewReader(string(payload)), configDir, "s1", statusFile, nowForTest)), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := hook("ssh other.example uptime"); d.Decision != Deny {
		t.Fatalf("unlisted host: %+v", d)
	}
	if d := hook("ssh devbox.example uptime"); d.Decision == Deny || strings.Contains(d.Reason, "danger list matches") {
		t.Fatalf("own host: %+v", d)
	}
	got := piauto.Refusals(statusFile, refusalsShown, nowForTest.Add(-time.Minute))
	if len(got) != 1 || !strings.Contains(got[0], "ssh other.example uptime") || !strings.Contains(got[0], "a remote command (ssh)") ||
		strings.Contains(got[0], denyHint) {
		t.Errorf("refusals = %q", got)
	}
}

// A Gate Inbox call's target is this session's own child when the board
// records this session as the one that spawned it.
func TestSpawnedByReadsTheBoard(t *testing.T) {
	configDir := t.TempDir()
	st, err := store.Open(filepath.Join(configDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []store.Session{{ID: "parent01"}, {ID: "child001", SpawnedBy: "parent01"},
		{ID: "nested01", ParentID: "parent01"}, {ID: "other001"}} {
		if err := st.CreateSession(s); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	for _, c := range []struct {
		id         string
		own, known bool
	}{{"child001", true, true}, {"nested01", true, true}, {"other001", false, true}, {"missing1", false, false}} {
		if own, known := spawnedBy(configDir, "parent01", c.id); own != c.own || known != c.known {
			t.Errorf("%s: own %v known %v", c.id, own, known)
		}
	}
	if _, known := spawnedBy(t.TempDir(), "parent01", "child001"); known {
		t.Error("a board without a store knew the row")
	}
}
