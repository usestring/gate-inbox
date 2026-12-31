package sessioncmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestReadSessionHandsOffFourChoiceCodexApproval(t *testing.T) {
	h := newSessionHarness(t)
	parent := store.Session{ID: "fae00001", Tool: "codex", Name: "demo parent", Status: status.Working}
	if err := h.store.CreateSession(parent); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fixture, err := os.ReadFile("../dialog/testdata/codex/codex-0.157.0-mcp-tool-approval-w100.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, prompt, ok := strings.Cut(string(fixture), "  Field 1/1")
	if !ok {
		t.Fatal("MCP permission fixture has no dialog")
	}
	prompt = "  Field 1/1" + prompt
	review, err := os.ReadFile("../dialog/testdata/codex/codex-0.162.1-hook-review.txt")
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"approval": prompt, "review": string(review)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	child := store.Session{ID: "fac00001", Tool: "codex", Name: "demo worker", Cwd: dir, ParentID: parent.ID, Status: status.Waiting}
	if err := h.store.CreateSession(child); err != nil {
		t.Fatal(err)
	}
	cmd := fmt.Sprintf("cd %q && cat approval && while [ ! -e advance ]; do sleep 0.02; done && printf '\\033[2J\\033[H' && cat review && exec cat", dir)
	if err := h.driver.Create(child.ID, dir, cmd, nil, 100, 24); err != nil {
		t.Fatal(err)
	}
	read := waitForSessionOutput(t, h.sessions, parent.ID, child.ID, "enter to submit")
	approval := read.Digest.NativeApproval
	if approval == nil || read.Digest.RelayAsk != nil || len(approval.Choices) != 4 {
		t.Fatalf("digest does not carry the four-choice native handoff: %+v", read.Digest)
	}
	text := FormatSessionScreen(read)
	if !strings.Contains(text, approval.Action) || !strings.Contains(text, "approval_ref") {
		t.Fatalf("formatted reply is missing the operator entry or follow-up:\n%s", text)
	}
	assertState := func(ref, want string) {
		t.Helper()
		read, err := h.sessions.ReadWithApproval(parent.ID, child.ID, "", ref)
		if err != nil {
			t.Fatal(err)
		}
		got := read.Digest.ApprovalOutcome
		if got == nil || got.State != want || got.Ref != ref || got.Evidence == "" {
			t.Fatalf("approval outcome = %+v, want %q with evidence", got, want)
		}
		digest, err := h.sessions.ReadWithOptions(parent.ID, child.ID, ReadOptions{View: ReadDigestView, ApprovalRef: ref})
		if err != nil {
			t.Fatal(err)
		}
		got = digest.Digest.ApprovalOutcome
		if digest.Mode != ReadDigestView || digest.Output != "" || got == nil || got.State != want || got.Ref != ref {
			t.Fatalf("digest approval outcome = %+v in mode %q with output %q, want %s for %s", got, digest.Mode, digest.Output, want, ref)
		}
		if want == store.NativeApprovalLive && (digest.Digest.NativeApproval == nil || digest.Digest.NativeApproval.Ref != ref) {
			t.Fatalf("digest native approval = %+v, want %s", digest.Digest.NativeApproval, ref)
		}
	}
	assertState(approval.Ref, store.NativeApprovalLive)
	relaysOn := h.sessions.loadConfig
	turnChildDialogRelaysOff(h)
	off, err := h.sessions.ReadWithOptions(parent.ID, child.ID, ReadOptions{View: ReadDigestView})
	h.sessions.loadConfig = relaysOn
	if err != nil {
		t.Fatal(err)
	}
	if off.Digest.NativeApproval != nil || !strings.Contains(off.Digest.Next, "Do not ask them the same question") {
		t.Fatalf("relays off: digest = %+v, want the approval left to the user on the board", off.Digest)
	}
	_, err = h.sessions.Answer(parent.ID, child.ID, "Allow", true)
	if !errors.Is(err, errNativeApproval) || !strings.Contains(err.Error(), approval.Action) {
		t.Fatalf("answer_session should give the exact native action: %v", err)
	}
	_, err = h.sessions.AnswerKeys(parent.ID, child.ID, []string{"Enter"}, true)
	if !errors.Is(err, errNativeApproval) || !strings.Contains(err.Error(), approval.Action) {
		t.Fatalf("keys should give the exact native action: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "advance"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	read = waitForSessionOutput(t, h.sessions, parent.ID, child.ID, "hook needs review")
	if read.Digest.NativeApproval != nil {
		t.Fatalf("a hook review was presented as a live native approval: %+v", read.Digest.NativeApproval)
	}
	assertState(approval.Ref, store.NativeApprovalCleared)
	assertState("fae00002/"+strings.SplitN(approval.Ref, "/", 2)[1], store.NativeApprovalUnknown)
}

// A three-choice Codex prompt is observed for the board, but a Codex parent
// can still put it to its user with its own question tool. read_session keeps
// handing it relay_ask and no operator action, so one approval is never asked
// for twice.
func TestReadSessionKeepsThreeChoiceCodexApprovalConversational(t *testing.T) {
	h := newSessionHarness(t)
	parent := store.Session{ID: "fae00011", Tool: "codex", Name: "demo parent", Status: status.Working}
	if err := h.store.CreateSession(parent); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	prompt := "  Would you like to run the following command?\n\n" +
		"  Reason: Check the sample endpoint\n" +
		"  $ TOKEN=FAKE_FIXTURE_VALUE printf '%s' demo\n\n" +
		"› 1. Yes, proceed (y)\n" +
		"  2. Yes, and don't ask again for commands that start with `printf` (p)\n" +
		"  3. No, and tell Codex what to do differently (esc)\n\n" +
		"  Press enter to confirm or esc to cancel\n"
	if err := os.WriteFile(filepath.Join(dir, "approval"), []byte(prompt), 0o600); err != nil {
		t.Fatal(err)
	}
	child := store.Session{ID: "fac00011", Tool: "codex", Name: "demo worker", Cwd: dir, ParentID: parent.ID, Status: status.Waiting}
	if err := h.store.CreateSession(child); err != nil {
		t.Fatal(err)
	}
	if err := h.driver.Create(child.ID, dir, fmt.Sprintf("cd %q && cat approval && exec cat", dir), nil, 100, 24); err != nil {
		t.Fatal(err)
	}
	read := waitForSessionOutput(t, h.sessions, parent.ID, child.ID, "Press enter to confirm")
	if read.Digest.NativeApproval != nil || read.Digest.RelayAsk == nil {
		t.Fatalf("a three-choice prompt left the conversational relay: native %+v, relay_ask %+v",
			read.Digest.NativeApproval, read.Digest.RelayAsk)
	}
	if text := FormatSessionScreen(read); strings.Contains(text, "open approval ") || strings.Contains(text, "FAKE_FIXTURE_VALUE") {
		t.Fatalf("formatted reply carries an operator action or the credential:\n%s", text)
	}
}
