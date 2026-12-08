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
