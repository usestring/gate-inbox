package sessioncmd

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/migrate"
	"github.com/usestring/gate-inbox/internal/promptcache"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/trackusage"
)

// Moving a session to another machine.
//
// A move takes one Claude Code conversation off the board it runs on and
// resumes the same conversation id on another board: this machine's, or a
// worker's. The conversation is the transcript file, so the move copies it
// into the target's project directory for the directory it will run in,
// and the target's board launches the resume the way a revive does --
// through its own settings file, its own provider and account wiring, and
// its own adoption. That is the point: a resume started by hand on another
// machine runs under that machine's ~/.claude/settings.json, whose env beats
// the process environment, and so can send a provider's key to the wrong
// endpoint. A board launch carries the endpoint in the session's own
// --settings file, which beats the user's.
//
// Three steps, each on the board that owns its half: the source exports the
// transcript (ExportMove), the target imports it and starts the resume
// (ImportMove), and only once that is running does the source end its
// process and file its row away (FinishMove). A source that wrote more to
// its transcript in between is left running and the target is taken back
// (AbortMove), so the conversation never forks and the boards between them
// keep exactly one row for it.

// MoveExport is a session's conversation as its board hands it over.
type MoveExport struct {
	// Session is the source's id on its own board.
	Session      string `json:"session"`
	Name         string `json:"name"`
	Tool         string `json:"tool"`
	Group        string `json:"group,omitempty"`
	Conversation string `json:"conversation"`
	Provider     string `json:"provider,omitempty"`
	Account      string `json:"account,omitempty"`
	Model        string `json:"model,omitempty"`
	Effort       string `json:"effort,omitempty"`
	// TrackUsageAs is the source's declared workload, so the moved session
	// stays tracked under it.
	TrackUsageAs string `json:"track_usage_as,omitempty"`
	// SkipPermissions is carried so the move keeps what the operator chose.
	SkipPermissions bool `json:"skip_permissions,omitempty"`
	// Cwd is where the source runs on its machine.
	Cwd string `json:"cwd"`
	// Directory is the worker's launch grant directory, set when a worker
	// exports, so the controller can map Cwd onto its own checkout of it.
	Directory string `json:"directory,omitempty"`
	// Context is the context the transcript's last turn recorded, in
	// tokens: what the target must have room for.
	Context int `json:"context,omitempty"`
	// Digest is the transcript's SHA-256, which FinishMove checks the
	// source still has before ending it.
	Digest     string `json:"digest"`
	Transcript []byte `json:"transcript"`
}

// MoveImport is what a target board resumes a moved conversation from.
type MoveImport struct {
	Export MoveExport
	// Directory is where the session runs on this machine.
	Directory string
	// RemoteLaunch records an import a controller asked for, so the same
	// grant can take it back (AbortMove) or steer it.
	RemoteLaunch *store.RemoteLaunch
}

// MaxMoveTranscript bounds the transcript a move carries. Every byte of it
// goes over SSH inside one JSON request, base64-encoded.
const MaxMoveTranscript = 192 << 20

// ErrMoveDiverged is FinishMove refusing to end a source whose transcript
// changed after it was exported: the copy the target resumed is missing
// what came after, so the target is taken back instead.
var ErrMoveDiverged = errors.New("the source's transcript changed while it was being moved")

// conversationIDPattern is the shape of a Claude Code conversation id, which
// becomes a file name on the target, so nothing else is let through.
var conversationIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)

// ExportMove reads targetID's conversation for a move. callerID is the
// session asking, "" for the operator's shell or a controller board.
func (s *Sessions) ExportMove(callerID, targetID string) (MoveExport, error) {
	runtime, err := s.open()
	if err != nil {
		return MoveExport{}, err
	}
	defer runtime.store.Close()
	if callerID != "" {
		if _, err := runtime.caller(callerID); err != nil {
			return MoveExport{}, err
		}
	}
	target, err := runtime.agent(targetID)
	if err != nil {
		return MoveExport{}, err
	}
	return s.exportMove(runtime, callerID, target)
}

func (s *Sessions) exportMove(runtime *runtime, callerID string, target store.Session) (MoveExport, error) {
	if callerID != "" && target.ID == callerID {
		return MoveExport{}, errors.New("a session cannot move itself: ending the source would end this call; ask the operator or a sibling session")
	}
	if err := RefuseReplaced(target, "move"); err != nil {
		return MoveExport{}, err
	}
	if target.Archived {
		return MoveExport{}, fmt.Errorf("%s is archived; restore it before moving it", target.ID)
	}
	if target.TmuxPaneID != "" {
		return MoveExport{}, fmt.Errorf("%s runs in a pane the board did not start, which a move could not end; restart it from the board first", target.ID)
	}
	tool, err := movableTool(&runtime.cfg, target.Tool)
	if err != nil {
		return MoveExport{}, err
	}
	if runtime.driver.Exists(target.ID) {
		if err := runtime.restHold(target); err != nil {
			return MoveExport{}, fmt.Errorf("move it once it is at rest: %w", err)
		}
	}
	transcript, err := migrate.Locate(s.roots, target.Tool, tool, target)
	if err != nil {
		return MoveExport{}, err
	}
	raw, err := readMoveTranscript(transcript.Path)
	if err != nil {
		return MoveExport{}, err
	}
	export := MoveExport{
		Session: target.ID, Name: target.Name, Tool: target.Tool, Group: target.Group,
		Conversation: target.AgentSessionID, Provider: target.Provider, Account: target.Account,
		Model: target.Model, Effort: target.Effort, TrackUsageAs: target.TrackUsageAs, SkipPermissions: target.SkipPermissions,
		Cwd: target.Cwd, Digest: digestOf(raw), Transcript: raw,
	}
	if u := promptcache.ReadTranscript(transcript.Path).Usage; u != nil {
		export.Context = u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	}
	return export, nil
}

// movableTool is the tool a move can carry a conversation of: Claude Code's
// transcript layout, resumed by id.
func movableTool(cfg *config.Config, name string) (config.Tool, error) {
	tool, known := cfg.Tools[name]
	if !known {
		return config.Tool{}, fmt.Errorf("tool %s is not configured here", name)
	}
	if migrate.Format(name, tool) != search.ToolClaude {
		return config.Tool{}, fmt.Errorf("only Claude Code conversations can be moved to another machine; %s is not one", name)
	}
	if !strings.Contains(tool.ResumeByIDCommand, "{id}") {
		return config.Tool{}, fmt.Errorf("tool %s has no resume_by_id_command naming {id}, so a moved conversation could not be resumed by id", name)
	}
	return tool, nil
}

func readMoveTranscript(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > MaxMoveTranscript {
		return nil, fmt.Errorf("the transcript is %d MB, over the %d MB a move carries", info.Size()>>20, MaxMoveTranscript>>20)
	}
	return os.ReadFile(path)
}

func digestOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ImportMove writes a moved conversation's transcript where Claude Code
// looks for it under in.Directory and resumes it there on a new row, through
// the same relaunch a revive takes. The source's provider and account are
// kept, and a move this board cannot keep them for is refused, since cache
// continuity is why a conversation is moved rather than started over. A
// context bigger than the window the resume would get is relaunched on the
// 1M window when the model has one, and refused otherwise.
func (s *Sessions) ImportMove(in MoveImport) (moved Session, err error) {
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	e := in.Export
	if !conversationIDPattern.MatchString(e.Conversation) {
		return Session{}, fmt.Errorf("invalid conversation id %q", e.Conversation)
	}
	if digestOf(e.Transcript) != e.Digest {
		return Session{}, errors.New("the moved transcript does not match its digest")
	}
	tool, err := movableTool(&runtime.cfg, e.Tool)
	if err != nil {
		return Session{}, err
	}
	dir, err := resolveTerminalDirectory(in.Directory)
	if err != nil {
		return Session{}, fmt.Errorf("no directory to run the moved session in: %w", err)
	}
	if err := runtime.refuseResumed(e.Conversation); err != nil {
		return Session{}, err
	}
	if e.Provider != "" {
		if offered := providers.Runnable(runtime.cfg, e.Tool, tool); !slices.Contains(offered, e.Provider) {
			return Session{}, fmt.Errorf("%s runs on provider %s, which %s cannot run on here (offered: %s); moving it elsewhere would replay it uncached",
				e.Name, e.Provider, e.Tool, strings.Join(offered, ", "))
		}
	}
	if e.Account != "" {
		if err := accounts.Check(tool, e.Account); err != nil {
			return Session{}, fmt.Errorf("%s runs on account %s, which this machine cannot launch on: %w", e.Name, e.Account, err)
		}
	}
	tracked, err := trackusage.Normalize(e.TrackUsageAs)
	if err != nil {
		return Session{}, fmt.Errorf("the moved session's workload: %w", err)
	}
	fit, err := fitMoveWindow(e.Model, e.Context, claudeWindowSettings(s.roots.ClaudeHome))
	if err != nil {
		return Session{}, fmt.Errorf("%s: %w", e.Name, err)
	}
	path := filepath.Join(s.roots.ClaudeHome, "projects", claudeProjectDir(dir), e.Conversation+".jsonl")
	undoTranscript, err := placeMoveTranscript(path, e.Transcript)
	if err != nil {
		return Session{}, err
	}
	defer func() {
		if err != nil {
			undoTranscript()
		}
	}()
	row := store.Session{
		ID: uuid.NewString()[:8], Name: e.Name, Tool: e.Tool, Cwd: dir, Group: runtime.liveGroup(e.Group),
		Status: status.Starting, AgentSessionID: e.Conversation, Model: fit.Model, Effort: e.Effort,
		Account: e.Account, Provider: e.Provider, SkipPermissions: e.SkipPermissions, NameSource: store.SourceUser,
		TrackUsageAs: tracked,
	}
	if err := runtime.store.CreateSession(row); err != nil {
		return Session{}, err
	}
	manager := hooks.NewManager(s.configDir)
	undoRow := func() {
		_ = runtime.driver.Kill(row.ID)
		_ = runtime.store.ForgetRemoteLaunch(row.ID)
		_ = runtime.store.Delete(row.ID)
		_ = os.Remove(manager.SessionSettingsPath(row.ID))
	}
	defer func() {
		if err != nil {
			undoRow()
		}
	}()
	if in.RemoteLaunch != nil {
		record := *in.RemoteLaunch
		record.SessionID = row.ID
		if err := runtime.store.RecordRemoteLaunch(record); err != nil {
			return Session{}, err
		}
	}
	if err := writeSpawnCompactWindow(runtime.store, manager, tool, row); err != nil {
		return Session{}, err
	}
	if fit.EnableOneMillion {
		if err := manager.SetSessionEnv(row.ID, hooks.OneMillionContextEnv, "0"); err != nil {
			return Session{}, err
		}
	}
	slot, err := s.pace(runtime, row.ID, true)
	if err != nil {
		return Session{}, err
	}
	var notes relaunchNotes
	launched, err := s.relaunchWarning(runtime, row, "", slot, notes.add)
	if err != nil {
		return Session{}, err
	}
	// The pane is the start this can confirm: it runs the CLI and then a
	// shell, so it outlives a CLI that exits, and the board's own status
	// reports a resume that failed after this.
	if !runtime.driver.Exists(row.ID) {
		return Session{}, fmt.Errorf("the resumed %s's pane did not open; nothing was moved", e.Tool)
	}
	fresh, err := runtime.store.Get(row.ID)
	if err != nil {
		return Session{}, err
	}
	if fresh.Provider != e.Provider || accounts.Normalize(fresh.Account) != accounts.Normalize(e.Account) {
		return Session{}, fmt.Errorf("the resume came up on %s rather than where %s ran (%s), so it was taken back: %s",
			placeOf(fresh), e.Name, placeOf(row), notes.String())
	}
	fresh.Status = launched.DefaultStatus
	info := runtime.sessionInfo(fresh, true, false)
	info.AccountNote = fit.Note
	return info, nil
}

func placeOf(sess store.Session) string {
	switch {
	case sess.Provider != "":
		return "provider " + sess.Provider
	case sess.Account != "":
		return "account " + sess.Account
	}
	return "the CLI's own login"
}

// refuseResumed refuses a conversation a live row here already holds:
// resuming it twice would fork it.
func (r *runtime) refuseResumed(conversation string) error {
	sessions, err := r.store.ListSessions(false)
	if err != nil {
		return err
	}
	for _, sess := range sessions {
		if sess.AgentSessionID == conversation && !sess.Archived {
			return fmt.Errorf("conversation %s is already %s's here; archive it before moving the conversation in", conversation, sess.ID)
		}
	}
	return nil
}

// liveGroup is group when this board has it and it is not archived, and ""
// otherwise: a moved row is filed with the source's group when the target
// keeps one of that name.
func (r *runtime) liveGroup(group string) string {
	if group == "" {
		return ""
	}
	groups, err := r.store.Groups()
	if err != nil {
		return ""
	}
	archived := map[string]bool{}
	found := false
	for _, g := range groups {
		archived[g.Name] = g.Archived
		found = found || g.Name == group
	}
	if !found || store.EffectivelyArchived(archived, group) {
		return ""
	}
	return group
}

// claudeProjectDir is Claude Code's directory name for a working directory:
// every character outside [A-Za-z0-9] becomes a dash.
func claudeProjectDir(dir string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '-'
	}, dir)
}

// placeMoveTranscript writes raw to path, returning how to undo it. A file
// already there is kept when it is raw or the start of it, which is a
// conversation moved back to a machine it ran on before; anything else is a
// different conversation under the same id, and is refused rather than
// overwritten.
func placeMoveTranscript(path string, raw []byte) (undo func(), err error) {
	existing, err := os.ReadFile(path)
	switch {
	case err == nil && bytes.Equal(existing, raw):
		return func() {}, nil
	case err == nil && !bytes.HasPrefix(raw, existing):
		return nil, fmt.Errorf("%s already holds a different conversation under this id; nothing was moved", path)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".move-*.jsonl")
	if err != nil {
		return nil, err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	if existing != nil {
		return func() { _ = os.WriteFile(path, existing, 0o600) }, nil
	}
	return func() { _ = os.Remove(path) }, nil
}

// FinishMove ends the source of a move once its target is running, and
// files its row away so the conversation has one row. digest is the
// transcript the target resumed; a source whose transcript no longer
// matches it is left running and ErrMoveDiverged returned, for the caller
// to take the target back.
func (s *Sessions) FinishMove(callerID, targetID, digest string) (Session, error) {
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	target, err := runtime.agent(targetID)
	if err != nil {
		return Session{}, err
	}
	if callerID != "" && target.ID == callerID {
		return Session{}, errors.New("a session cannot move itself")
	}
	if target.Archived {
		return runtime.sessionInfo(target, false, false), nil
	}
	tool, err := movableTool(&runtime.cfg, target.Tool)
	if err != nil {
		return Session{}, err
	}
	transcript, err := migrate.Locate(s.roots, target.Tool, tool, target)
	if err != nil {
		return Session{}, err
	}
	raw, err := readMoveTranscript(transcript.Path)
	if err != nil {
		return Session{}, err
	}
	if digestOf(raw) != digest {
		return Session{}, fmt.Errorf("%w; %s was left running here", ErrMoveDiverged, target.ID)
	}
	if runtime.driver.Exists(target.ID) {
		if err := s.endSession(runtime, target, store.EndKilled); err != nil {
			return Session{}, err
		}
	}
	if _, err := runtime.store.ArchiveSession(target.ID); err != nil {
		return Session{}, err
	}
	recordArchiveWhy(runtime, target.ID, "archived here after its conversation moved to another host")
	target.Status, target.Archived = status.Dead, true
	return runtime.sessionInfo(target, false, false), nil
}

// AbortMove takes back a session ImportMove started: it ends its pane and
// deletes its row, leaving the source the only row for the conversation.
func (s *Sessions) AbortMove(id string) error {
	runtime, err := s.open()
	if err != nil {
		return err
	}
	defer runtime.store.Close()
	target, err := runtime.agent(id)
	if err != nil {
		return err
	}
	_ = runtime.driver.Kill(target.ID)
	_ = runtime.store.ForgetRemoteLaunch(target.ID)
	_ = os.Remove(hooks.NewManager(s.configDir).SessionSettingsPath(target.ID))
	return runtime.store.Delete(target.ID)
}

// HoldsSession reports whether id is a live (not archived) row on this
// board, for a move deciding which side the source is on. id resolves as
// ExportMove resolves it, a row id or the conversation id a row holds, so
// the two agree on which side a session is.
func (s *Sessions) HoldsSession(id string) (bool, error) {
	if _, err := os.Stat(s.statePath()); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	st, err := store.Open(s.statePath())
	if err != nil {
		return false, err
	}
	defer st.Close()
	sess, err := st.GetAny(strings.TrimSpace(id))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !sess.Archived, nil
}
