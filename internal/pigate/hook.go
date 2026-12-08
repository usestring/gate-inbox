package pigate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/mcpshared"
	"github.com/usestring/gate-inbox/internal/mergegate"
	"github.com/usestring/gate-inbox/internal/parentseal"
	"github.com/usestring/gate-inbox/internal/piauto"
	"github.com/usestring/gate-inbox/internal/piext"
	"github.com/usestring/gate-inbox/internal/store"
)

// Hook answers `gate-inbox hook pi PreToolUse`: the call on in, the decision
// as JSON. A payload it cannot read asks, and the extension reads any answer
// it cannot read, or none, the same way.
func Hook(in io.Reader, configDir, sessionID, statusFile string, now time.Time) string {
	d := Decision{Decision: Ask, Reason: "Gate Inbox could not read the call"}
	raw, err := io.ReadAll(io.LimitReader(in, 1<<20))
	var req Request
	if err == nil && len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &req) == nil && req.ToolName != "" {
		home, _ := os.UserHomeDir()
		proposals := proposalsOn(configDir)
		d = Decide(Env{
			ConfigDir: configDir, SessionID: sessionID, StatusFile: statusFile,
			Home: home, ClaudeHome: convo.ClaudeHome(),
			MergeGate:       func(command, cwd string) (string, bool) { return mergeGate(configDir, command, cwd) },
			OperationRules:  func(call grant.Call) []store.PiOperationRule { return configuredOperationRules(configDir, call) },
			AutoMode:        func(r piauto.Request) piauto.Answer { return askAutoMode(configDir, sessionID, r) },
			SkipPermissions: os.Getenv(envname.SkipPermissions) == "1" || boardSkipsPermissions(configDir),
			AskOnDeny:       askOnDeny(os.Getenv(envname.PiGate)),
			BashSandboxed:   func() bool { return bashSandboxed(configDir) },
			OwnHosts:        ownHosts(configDir),
			Warn:            warnPatterns(configDir),
			Spawned:         func(id string) (bool, bool) { return spawnedBy(configDir, sessionID, id) },
			ApprovedFixes: func() []Fix {
				if !proposals {
					return nil
				}
				return approvedFixes(configDir)
			},
			Now: now,
		}, req)
		if proposals {
			logDecision(configDir, sessionID, statusFile, req, d, home, now)
		}
		if d.Decision == Deny && statusFile != "" {
			piauto.RecordRefusal(statusFile, piauto.Request{Tool: d.Tool, Input: req.ToolInput},
				strings.TrimSuffix(d.Reason, denyHint), now)
		}
		if proposals && d.Decision != Allow && Recordable(d.Layer) {
			reportBlock(configDir, sessionID, BlockReport{Tool: d.Tool, Input: req.ToolInput, Cwd: req.Cwd,
				Decision: d.Decision, Layer: d.Layer, Reason: d.Reason, PDeny: d.PDeny})
		}
	}
	if len(d.OperationRules) != 0 {
		if err := recordOperationRules(configDir, d.OperationRules); err != nil {
			slog.Warn("record Pi operation rules", "error", err)
		}
	}
	out, err := json.Marshal(d)
	if err != nil {
		return `{"permissionDecision":"ask"}`
	}
	return string(out)
}

// askOnDeny reads a pi tool's gate setting: only "" and "auto" refuse a
// denied call back to the agent, so a typo puts every denial to the user.
func askOnDeny(setting string) bool {
	setting = strings.ToLower(strings.TrimSpace(setting))
	return setting != "" && setting != "auto"
}

// bashSandboxed reads the board's sandbox setting for pi's bash tool. A
// config it cannot read counts as unsandboxed, as the extension then asks
// before every command rather than sandboxing it.
func bashSandboxed(configDir string) bool {
	cfg, err := config.LoadDir(configDir)
	return err == nil && !piext.BashUnsandboxed(cfg)
}

// ownHosts reads the user's own machines from the board's config.
func ownHosts(configDir string) []string {
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return nil
	}
	return cfg.PiAutoMode.OwnHosts
}

// warnPatterns reads the patterns the board's config adds to the warn list.
func warnPatterns(configDir string) []string {
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return nil
	}
	return cfg.PiAutoMode.Warn
}

// spawnedBy reports whether the board's row id was spawned by session, and
// whether the board has that row.
func spawnedBy(configDir, session, id string) (own, known bool) {
	path := filepath.Join(configDir, "state.db")
	if _, err := os.Stat(path); err != nil || session == "" {
		return false, false
	}
	st, err := store.OpenExisting(path)
	if err != nil {
		return false, false
	}
	defer st.Close()
	row, err := st.Get(id)
	if err != nil {
		return false, false
	}
	return store.SpawnerOf(row) == session, true
}

// boardSkipsPermissions reads the board setting that skips permissions for
// every pi session. It is read on each call, so turning it on or off reaches
// sessions already running. A store it cannot read keeps the checks.
func boardSkipsPermissions(configDir string) bool {
	path := filepath.Join(configDir, "state.db")
	if _, err := os.Stat(path); err != nil {
		return false
	}
	st, err := store.OpenExisting(path)
	if err != nil {
		return false
	}
	defer st.Close()
	return st.PiSkipPermissions()
}

func recordOperationRules(configDir string, rules []store.PiOperationRule) error {
	path := filepath.Join(configDir, "state.db")
	if _, err := os.Stat(path); err != nil {
		return err
	}
	st, err := store.OpenExisting(path)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.CountPiOperationRules(rules)
}

// mergeGate is the merge-gate mod's check (merge-gate-check) for a pi call.
// When it does not allow the merge it says why, in merge-gate-check's words,
// so the model learns what would have to change rather than only that the
// call needs approval.
func mergeGate(configDir, command, cwd string) (string, bool) {
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return "", false
	}
	if !cfg.MergeGate.Enabled() {
		return "merge gate: no standing merge authority is configured", false
	}
	m, ok := mergegate.Parse(command, cwd)
	if !ok {
		return "merge gate: the standing merge authority does not cover that shape of command", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := mergegate.Check(ctx, cfg.MergeGate, m); err != nil {
		return "merge gate: " + err.Error(), false
	}
	return fmt.Sprintf("Gate Inbox merge gate: the standing merge authority covers a squash merge of #%d", m.Number), true
}

// askAutoMode posts the call to the board's shared loopback server, which
// holds the classifier keys and asks the classifier (piauto.Handler). This
// process never reads a classifier key, and under confinement
// (package keyconfine) not the caller key either: it proves its session with
// the token in the session's own MCP config, the one key-dir file left
// visible to it, and checks the server with a proof keyed by that token
// before sending it. A server that is not running, or not the board's own,
// or any failure, is an answer with no verdict in it.
func askAutoMode(configDir, sessionID string, r piauto.Request) piauto.Answer {
	down := piauto.Answer{Note: "pi auto mode is unavailable: the board's shared server is not answering"}
	url := mcpshared.URL(configDir)
	token := callerToken(configDir, sessionID)
	if token == "" {
		return piauto.Answer{Note: "pi auto mode is unavailable: this session has no token for the board's shared server"}
	}
	if !mcpshared.HealthyFor(url, sessionID, token) {
		return down
	}
	body, err := json.Marshal(r)
	if err != nil {
		return down
	}
	ctx, cancel := context.WithTimeout(context.Background(), piauto.Timeout+2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(url, "/")+piauto.Path, bytes.NewReader(body))
	if err != nil {
		return down
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(mcpshared.CallerHeader, sessionID)
	req.Header.Set(mcpshared.CallerTokenHeader, token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return down
	}
	defer resp.Body.Close()
	var a piauto.Answer
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&a) != nil {
		return down
	}
	return a
}

// callerToken is the session's token for the board's shared server, or ""
// when it has none.
func callerToken(configDir, sessionID string) string {
	if token := mcpshared.SessionToken(configDir, sessionID); token != "" {
		return token
	}
	// An unconfined session with no config of its own can still derive its
	// token from the key.
	token, _ := parentseal.ExistingCallerToken(configDir, sessionID)
	return token
}

// proposalsOn reports whether the Pi gate proposals trial is on. A config it
// cannot read is off.
func proposalsOn(configDir string) bool {
	cfg, err := config.LoadDir(configDir)
	return err == nil && cfg.PiGateProposals.Enabled
}

// reportBlockTimeout bounds posting a block, which the blocked call waits on.
const reportBlockTimeout = 2 * time.Second

// reportBlock posts a blocked call to the board's shared server, which counts
// it toward a proposal (package piproposals). It checks the server as
// askAutoMode does before sending the token, and drops the report on any
// failure: a missed block only delays a proposal.
func reportBlock(configDir, sessionID string, b BlockReport) {
	url := mcpshared.URL(configDir)
	token := callerToken(configDir, sessionID)
	if token == "" || !mcpshared.HealthyFor(url, sessionID, token) {
		return
	}
	body, err := json.Marshal(b)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), reportBlockTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(url, "/")+BlocksPath, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(mcpshared.CallerHeader, sessionID)
	req.Header.Set(mcpshared.CallerTokenHeader, token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		slog.Debug("report Pi gate block", "error", err)
		return
	}
	_ = resp.Body.Close()
}
