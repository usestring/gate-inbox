package remotehost

import (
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
