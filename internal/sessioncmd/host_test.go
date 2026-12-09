package sessioncmd

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

func TestHostSnapshotReportsLiveWorkerSessions(t *testing.T) {
	h := newSessionHarness(t)
	snapshot, err := h.sessions.HostSessions()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Matched != 1 || len(snapshot.Sessions) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if row := snapshot.Sessions[0]; row.ID != h.caller.ID || row.Name != h.caller.Name || !row.Running {
		t.Fatalf("worker session = %+v, want live %s", row, h.caller.ID)
	}
	if err := h.sessions.AttachHost("unknown"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("attach unknown session = %v", err)
	}
	if err := h.driver.Kill(h.caller.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.sessions.AttachHost(h.caller.ID); err == nil || !strings.Contains(err.Error(), "no live pane") {
		t.Fatalf("attach stopped session = %v", err)
	}
}

func TestHostSnapshotRequiresAnExistingBoard(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewSessions(dir, CLIVocabulary()).HostSessions(); !os.IsNotExist(err) {
		t.Fatalf("snapshot of missing board = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("config must not be created by a snapshot: %v", err)
	}
}

func TestHostSnapshotMarksStatusesStaleWhenTheWorkerStopsPolling(t *testing.T) {
	h := newSessionHarnessWithConfig(t, "poll_interval = \"20s\"\n"+sessionConfig)
	if err := h.store.UpdateStatus(h.caller.ID, "waiting"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, tc := range []struct {
		name      string
		heartbeat string
		stale     bool
	}{
		{"missing heartbeat", "", true},
		{"polling at a custom interval", strconv.FormatInt(now.Add(-40*time.Second).UnixNano(), 10), false},
		{"stopped polling", strconv.FormatInt(now.Add(-time.Hour).UnixNano(), 10), true},
		{"unreadable heartbeat", "bad", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.heartbeat != "" {
				if err := h.store.SetSetting(store.PollerHeartbeatKey, tc.heartbeat); err != nil {
					t.Fatal(err)
				}
			}
			snapshot, err := h.sessions.HostSessions()
			if err != nil {
				t.Fatal(err)
			}
			if len(snapshot.Sessions) != 1 || snapshot.Sessions[0].Status != "waiting" || !snapshot.Sessions[0].Running {
				t.Fatalf("snapshot lost the last status or live pane: %+v", snapshot)
			}
			wire, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			var received struct {
				StatusesStale *bool `json:"statuses_stale"`
			}
			if err := json.Unmarshal(wire, &received); err != nil {
				t.Fatal(err)
			}
			if received.StatusesStale == nil || *received.StatusesStale != tc.stale {
				t.Fatalf("want statuses_stale = %v in %s", tc.stale, wire)
			}
		})
	}
}

func TestHostLaunchRequiresAnInboundGrantAndUsesTheWorkerDirectory(t *testing.T) {
	controllerToken := strings.Repeat("01", 32)
	reverseToken := strings.Repeat("02", 32)
	workdir := t.TempDir()
	grant := fmt.Sprintf("\n[remote_launch.controller]\ntoken_sha256 = %q\ndirectory = %q\n",
		fmt.Sprintf("%x", sha256.Sum256([]byte(controllerToken))), workdir)
	// A fixture using Claude's launch settings avoids requiring a second OS
	// sandbox inside the one that runs the test.
	fixture := filepath.Join(t.TempDir(), "worker-fixture")
	if err := os.WriteFile(fixture, []byte("#!/bin/sh\nexec cat\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	workerTool := fmt.Sprintf("\n[tools.worker-fixture]\ncommand = %q\nstatus_source = \"claude-hooks\"\n", fixture)
	h := newSessionHarnessWithConfig(t, sessionConfig+workerTool+grant)
	if err := h.store.SetSetting(store.PollerHeartbeatKey, fmt.Sprint(time.Now().UnixNano())); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", reverseToken} {
		if _, err := h.sessions.LaunchHost(HostLaunchRequest{Token: token, Tool: "worker-fixture"}); err == nil || !strings.Contains(err.Error(), "permission") {
			t.Fatalf("launch without the inbound grant: %v", err)
		}
	}
	if _, err := h.sessions.LaunchHost(HostLaunchRequest{Token: controllerToken, Tool: "terminal"}); err == nil {
		t.Fatal("remote launch accepted a shell")
	}
	snapshot, err := h.sessions.HostSessions()
	if err != nil || snapshot.Matched != 1 {
		t.Fatalf("refused launches created a session: %+v, %v", snapshot, err)
	}
	options, err := h.sessions.HostLaunchOptions(controllerToken)
	if err != nil || options.Directory != workdir || options.LiveAgents == nil || *options.LiveAgents != 1 {
		t.Fatalf("worker launch options = %+v, %v", options, err)
	}

	session, err := h.sessions.LaunchHost(HostLaunchRequest{
		Token: controllerToken, Tool: "worker-fixture", Name: "remote-build",
	})
	if err != nil || !session.Running {
		t.Fatalf("remote launch = %+v, %v", session, err)
	}
	row, err := h.store.Get(session.ID)
	if err != nil || row.Name != "remote-build" || !sameTerminalPath(row.Cwd, workdir) ||
		row.ParentID != "" || row.SkipPermissions || row.ChildrenSkipPermissions {
		t.Fatalf("remote worker row = %+v, %v", row, err)
	}

	configPath := filepath.Join(h.sessions.configDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(sessionConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sessions.LaunchHost(HostLaunchRequest{Token: controllerToken, Tool: "worker-fixture"}); err == nil {
		t.Fatal("launch accepted a revoked grant")
	}
}

// TestHostChildVerbsReachOnlyWhatTheGrantLaunched is the steering surface a
// controller gets: it reads, messages and polls the sessions its own grant
// launched, as the session that asked for each, and nothing else here.
func TestHostChildVerbsReachOnlyWhatTheGrantLaunched(t *testing.T) {
	controllerToken, otherToken := strings.Repeat("01", 32), strings.Repeat("03", 32)
	workdir := t.TempDir()
	grants := fmt.Sprintf("\n[remote_launch.controller]\ntoken_sha256 = %q\ndirectory = %q\n"+
		"\n[remote_launch.other]\ntoken_sha256 = %q\ndirectory = %q\n",
		fmt.Sprintf("%x", sha256.Sum256([]byte(controllerToken))), workdir,
		fmt.Sprintf("%x", sha256.Sum256([]byte(otherToken))), workdir)
	fixture := filepath.Join(t.TempDir(), "worker-fixture")
	if err := os.WriteFile(fixture, []byte("#!/bin/sh\nexec cat\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	workerTool := fmt.Sprintf("\n[tools.worker-fixture]\ncommand = %q\nstatus_source = \"claude-hooks\"\nactivity_cutoff = \"(?m)^\u276f\"\n", fixture)
	h := newSessionHarnessWithConfig(t, sessionConfig+workerTool+grants)
	if err := h.store.SetSetting(store.PollerHeartbeatKey, fmt.Sprint(time.Now().UnixNano())); err != nil {
		t.Fatal(err)
	}
	if options, err := h.sessions.HostLaunchOptions(controllerToken); err != nil || !options.Steering {
		t.Fatalf("worker did not report steering: %+v, %v", options, err)
	}
	for _, bad := range []HostLaunchRequest{
		{Token: controllerToken, Tool: "worker-fixture", Parent: "not/an-id"},
		{Token: controllerToken, Tool: "worker-fixture", ParentName: "orphan"},
	} {
		if _, err := h.sessions.LaunchHost(bad); err == nil {
			t.Fatalf("launch accepted parent %q named %q", bad.Parent, bad.ParentName)
		}
	}

	child, err := h.sessions.LaunchHost(HostLaunchRequest{Token: controllerToken, Tool: "worker-fixture",
		Name: "remote-build", Parent: "abcd1234", ParentName: "planner\x1b[31m"})
	if err != nil {
		t.Fatal(err)
	}
	launch, ok, err := h.store.RemoteLaunchOf(child.ID)
	if err != nil || !ok || launch.Grant != "controller" || launch.ParentID != "abcd1234" || launch.ParentName != "planner[31m" {
		t.Fatalf("launch record = %+v, %v, %v", launch, ok, err)
	}
	unparented, err := h.sessions.LaunchHost(HostLaunchRequest{Token: controllerToken, Tool: "worker-fixture"})
	if err != nil {
		t.Fatal(err)
	}

	status, err := h.sessions.HostChildStatus(HostChildRequest{Token: controllerToken,
		Sessions: []string{child.ID, h.caller.ID, "ffffffff", "../x"}})
	if err != nil || status.Matched != 1 || len(status.Sessions) != 1 || status.Sessions[0].ID != child.ID || !status.Sessions[0].Running {
		t.Fatalf("status for the controller = %+v, %v", status, err)
	}
	if status, err := h.sessions.HostChildStatus(HostChildRequest{Token: otherToken, Sessions: []string{child.ID}}); err != nil || len(status.Sessions) != 0 {
		t.Fatalf("another grant saw the controller's child: %+v, %v", status, err)
	}

	for _, req := range []HostChildRequest{
		{Token: otherToken, Session: child.ID},
		{Token: controllerToken, Session: h.caller.ID},
		{Token: controllerToken, Session: "ffffffff"},
		{Token: "", Session: child.ID},
	} {
		if _, err := h.sessions.HostChildRead(req); err == nil || !strings.Contains(err.Error(), "not launched here") {
			t.Fatalf("read of %s with another token = %v", req.Session, err)
		}
		req.Parent, req.Message = "abcd1234", "stop"
		if _, err := h.sessions.HostChildSend(req); err == nil || !strings.Contains(err.Error(), "not launched here") {
			t.Fatalf("send to %s with another token = %v", req.Session, err)
		}
	}
	if screen, err := h.sessions.HostChildRead(HostChildRequest{Token: controllerToken, Session: child.ID, View: ReadDigestView}); err != nil || screen.Session.ID != child.ID {
		t.Fatalf("controller read of its child = %+v, %v", screen.Session, err)
	}

	for _, req := range []HostChildRequest{
		{Token: controllerToken, Session: child.ID, Parent: "ffff0000", Message: "stop"},
		{Token: controllerToken, Session: child.ID, Message: "stop"},
		{Token: controllerToken, Session: unparented.ID, Parent: "abcd1234", Message: "stop"},
	} {
		if _, err := h.sessions.HostChildSend(req); err == nil || !strings.Contains(err.Error(), "only the session that launched") {
			t.Fatalf("send as %q to %s = %v", req.Parent, req.Session, err)
		}
	}
	sent, err := h.sessions.HostChildSend(HostChildRequest{Token: controllerToken, Session: child.ID,
		Parent: "abcd1234", Message: "Run the tests."})
	if err != nil || sent.MessageID == 0 {
		t.Fatalf("parent send = %+v, %v", sent, err)
	}
	queued, err := h.store.QueuedMessages(child.ID, 10)
	if err != nil || len(queued) != 1 || queued[0].SenderID != store.RemoteParentSenderID("controller", "abcd1234") ||
		queued[0].SenderName != "planner[31m on controller" {
		t.Fatalf("queued = %+v, %v", queued, err)
	}

	// Removing the grant takes back what it launched.
	configPath := filepath.Join(h.sessions.configDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(sessionConfig+workerTool), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sessions.HostChildRead(HostChildRequest{Token: controllerToken, Session: child.ID}); err == nil {
		t.Fatal("a revoked grant still read its child")
	}
}

// TestHostChildStatusReportsAChildOwedASendAsPending covers the controller's
// wait: it sees only the status, so a child that has booted but not yet had
// its task or its parent's message typed in must not read idle.
func TestHostChildStatusReportsAChildOwedASendAsPending(t *testing.T) {
	token := strings.Repeat("01", 32)
	workdir := t.TempDir()
	grants := fmt.Sprintf("\n[remote_launch.controller]\ntoken_sha256 = %q\ndirectory = %q\n",
		fmt.Sprintf("%x", sha256.Sum256([]byte(token))), workdir)
	fixture := filepath.Join(t.TempDir(), "worker-fixture")
	if err := os.WriteFile(fixture, []byte("#!/bin/sh\nexec cat\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// prompt_mode send has the board type the prompt in, as it does for
	// opencode's, rather than pass it on the command line.
	workerTool := fmt.Sprintf("\n[tools.worker-fixture]\ncommand = %q\nprompt_mode = \"send\"\nstatus_source = \"claude-hooks\"\nactivity_cutoff = \"(?m)^❯\"\n", fixture)
	h := newSessionHarnessWithConfig(t, sessionConfig+workerTool+grants)
	if err := h.store.SetSetting(store.PollerHeartbeatKey, fmt.Sprint(time.Now().UnixNano())); err != nil {
		t.Fatal(err)
	}
	child, err := h.sessions.LaunchHost(HostLaunchRequest{Token: token, Tool: "worker-fixture",
		Name: "remote-build", Prompt: "Run the tests.", Parent: "abcd1234", ParentName: "planner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpdateStatus(child.ID, "idle"); err != nil {
		t.Fatal(err)
	}
	reported := func() string {
		t.Helper()
		snapshot, err := h.sessions.HostChildStatus(HostChildRequest{Token: token, Sessions: []string{child.ID}})
		if err != nil || len(snapshot.Sessions) != 1 || !snapshot.Sessions[0].Running {
			t.Fatalf("status = %+v, %v", snapshot, err)
		}
		return snapshot.Sessions[0].Status
	}

	row, err := h.store.Get(child.ID)
	if err != nil || len(row.PendingInputs) == 0 {
		t.Fatalf("launch left nothing to type in: %+v, %v", row.PendingInputs, err)
	}
	if got := reported(); got != "pending" {
		t.Fatalf("idle child with its launch prompt untyped reported %q, want pending", got)
	}
	for _, input := range row.PendingInputs {
		if claimed, err := h.store.ClaimPendingInput(child.ID, input); err != nil || !claimed {
			t.Fatalf("claim %q = %v, %v", input, claimed, err)
		}
		if consumed, err := h.store.ConsumeClaimedPendingInput(child.ID, input); err != nil || !consumed {
			t.Fatalf("consume %q = %v, %v", input, consumed, err)
		}
	}
	if got := reported(); got != "idle" {
		t.Fatalf("idle child owed nothing reported %q, want idle", got)
	}

	if _, err := h.sessions.HostChildSend(HostChildRequest{Token: token, Session: child.ID,
		Parent: "abcd1234", Message: "And the linter."}); err != nil {
		t.Fatal(err)
	}
	if got := reported(); got != "pending" {
		t.Fatalf("idle child with its parent's message queued reported %q, want pending", got)
	}
}
