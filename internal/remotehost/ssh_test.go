package remotehost

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func TestMain(m *testing.M) { tmuxtest.Main(m) }

func TestSSHQuotesWorkerPathsAndSessionID(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "gate inbox's")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
printf '%s
' "$GATE_INBOX_HOME" "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	host := config.Host{SSH: "box", Binary: bin, Home: "/tmp/board $(exit 91)"}
	id := "sess'; exit 92; #"
	args := arguments(host, "-tt", "attach", id)
	if tail := args[len(args)-3 : len(args)-1]; !slices.Equal(tail, []string{"--", "box"}) {
		t.Fatalf("SSH destination argv = %q", tail)
	}
	// Run the same command a worker shell receives, using the fixture as
	// the worker binary.
	cmd := exec.Command("sh", "-c", args[len(args)-1])
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("parse worker command: %v: %s", err, out)
	}
	want := []string{host.Home, "host", "attach", id}
	if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, want) {
		t.Fatalf("worker argv = %q, want %q", got, want)
	}
}

func TestLaunchSendsCredentialsAndPromptOnlyOnSSHStdin(t *testing.T) {
	dir := t.TempDir()
	tokenDir := filepath.Join(dir, "channel-keys", "remote-launch")
	if err := os.MkdirAll(tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(tokenDir, "worker-token")
	token := strings.Repeat("01", 32)
	if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ssh := `#!/bin/sh
for arg do
	last=$arg
done
printf '%s' "$last" > "$TEST_SSH_ARGS"
cat > "$TEST_SSH_INPUT"
printf '%s\n' '{"id":"new-session","running":true}'
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(ssh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	argsPath, inputPath := filepath.Join(dir, "args"), filepath.Join(dir, "input")
	t.Setenv("TEST_SSH_ARGS", argsPath)
	t.Setenv("TEST_SSH_INPUT", inputPath)

	host := config.Host{SSH: "worker", LaunchTokenFile: "worker-token"}
	prompt := "preserve '$HOME' and `backticks`"
	sess, err := Launch(dir, host, sessioncmd.HostLaunchRequest{Tool: "fixture", Prompt: prompt})
	if err != nil || sess.ID != "new-session" {
		t.Fatalf("launch = %+v, %v", sess, err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil || strings.Contains(string(args), token) || strings.Contains(string(args), prompt) {
		t.Fatalf("unexpected SSH arguments: %q, %v", args, err)
	}
	input, err := os.ReadFile(inputPath)
	if err != nil || !strings.Contains(string(input), token) || !strings.Contains(string(input), prompt) {
		t.Fatalf("SSH stdin did not carry the requested fields: %v", err)
	}

	if err := os.Chmod(tokenPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Launch(dir, host, sessioncmd.HostLaunchRequest{Tool: "fixture"}); err == nil {
		t.Fatal("launch used a token readable by other users")
	}
}

// The child verbs carry the token, the parent and the message on SSH stdin
// alone, and an answer the worker did not confirm is not taken for one.
func TestChildVerbsSendTheTokenOnlyOnSSHStdin(t *testing.T) {
	dir := t.TempDir()
	tokenDir := filepath.Join(dir, "channel-keys", "remote-launch")
	if err := os.MkdirAll(tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("02", 32)
	if err := os.WriteFile(filepath.Join(tokenDir, "worker-token"), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ssh := `#!/bin/sh
printf '%s ' "$@" > "$TEST_SSH_ARGS"
cat > "$TEST_SSH_INPUT"
cat "$TEST_SSH_REPLY"
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(ssh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	argsPath, inputPath, replyPath := filepath.Join(dir, "args"), filepath.Join(dir, "input"), filepath.Join(dir, "reply")
	t.Setenv("TEST_SSH_ARGS", argsPath)
	t.Setenv("TEST_SSH_INPUT", inputPath)
	t.Setenv("TEST_SSH_REPLY", replyPath)
	reply := func(body string) {
		t.Helper()
		if err := os.WriteFile(replyPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	host := config.Host{SSH: "worker", LaunchTokenFile: "worker-token"}
	message := "run `make test` in $HOME"

	reply(`{"message_id":7}`)
	sent, err := ChildSend(dir, host, sessioncmd.HostChildRequest{Session: "abcd", Parent: "f00d", Message: message})
	if err != nil || sent.MessageID != 7 {
		t.Fatalf("send = %+v, %v", sent, err)
	}
	args, _ := os.ReadFile(argsPath)
	input, _ := os.ReadFile(inputPath)
	if strings.Contains(string(args), token) || strings.Contains(string(args), message) || !strings.Contains(string(args), "child-send") {
		t.Fatalf("SSH arguments carried the request: %q", args)
	}
	for _, want := range []string{token, `"parent":"f00d"`, `"session":"abcd"`} {
		if !strings.Contains(string(input), want) {
			t.Fatalf("SSH stdin lacks %s: %s", want, input)
		}
	}

	reply(`{}`)
	if _, err := ChildSend(dir, host, sessioncmd.HostChildRequest{Session: "abcd", Parent: "f00d", Message: message}); err == nil ||
		!strings.Contains(err.Error(), "read the session before sending it again") {
		t.Fatalf("an unconfirmed send was taken for a sent one: %v", err)
	}

	reply(`{"sessions":[{"id":"abcd","running":true,"status":"working"}],"matched":1}`)
	status, err := ChildStatus(dir, host, sessioncmd.HostChildRequest{Sessions: []string{"abcd", "beef"}})
	if err != nil || len(status.Sessions) != 1 || status.Sessions[0].Status != "working" {
		t.Fatalf("status = %+v, %v", status, err)
	}
	reply(`{"matched":0}`)
	if _, err := ChildStatus(dir, host, sessioncmd.HostChildRequest{Sessions: []string{"abcd"}}); err == nil {
		t.Fatal("a status with no session list was accepted")
	}

	for _, end := range []struct {
		verb string
		call func(string, config.Host, sessioncmd.HostChildRequest) (sessioncmd.Session, error)
	}{{"child-kill", ChildKill}, {"child-archive", ChildArchive}} {
		reply(`{"id":"abcd","status":"dead"}`)
		ended, err := end.call(dir, host, sessioncmd.HostChildRequest{Session: "abcd", Parent: "f00d"})
		if err != nil || ended.ID != "abcd" {
			t.Fatalf("%s = %+v, %v", end.verb, ended, err)
		}
		args, _ := os.ReadFile(argsPath)
		input, _ := os.ReadFile(inputPath)
		if strings.Contains(string(args), token) || !strings.Contains(string(args), end.verb) {
			t.Fatalf("%s SSH arguments: %q", end.verb, args)
		}
		for _, want := range []string{token, `"parent":"f00d"`, `"session":"abcd"`} {
			if !strings.Contains(string(input), want) {
				t.Fatalf("%s SSH stdin lacks %s: %s", end.verb, want, input)
			}
		}
		// A reply naming no session, or another, may follow an end the
		// worker carried out, so it is not taken as a refusal.
		for _, body := range []string{`{}`, `{"id":"beef"}`} {
			reply(body)
			if _, err := end.call(dir, host, sessioncmd.HostChildRequest{Session: "abcd", Parent: "f00d"}); !errors.Is(err, ErrUnconfirmed) {
				t.Fatalf("%s took %s for a confirmation: %v", end.verb, body, err)
			}
		}
	}
}
