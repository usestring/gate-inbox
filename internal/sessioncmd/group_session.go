package sessioncmd

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// Refiling a session under another group.
//
// A group is where the user files work on the board, and until this an agent
// could pick one only when it spawned a session: one left in the wrong
// heading stayed there until a person moved it. GroupSessions is that move
// and nothing else. It is not place_session, which changes who a row belongs
// to, nor move_session, which changes the machine it runs on: the row keeps
// its parent, its owner (spawned_by), its directory and its process, and the
// store carries its children and migration-linked rows along with it.
//
// The rule is narrower than adoption's because the change is: any top-level
// row may be refiled, the caller's own included, since the group says nothing
// about who answers it. A nested child is refused rather than moved out from
// under its parent, because a child is drawn in its parent's group.

// GroupedSession is what refiling one session did.
type GroupedSession struct {
	Requested string `json:"requested" jsonschema:"the id as it was given"`
	ID        string `json:"id,omitempty" jsonschema:"row id it resolved to; absent when refused"`
	Name      string `json:"name,omitempty"`
	From      string `json:"from,omitempty" jsonschema:"group it was in before; empty is the root"`
	Moved     bool   `json:"moved" jsonschema:"false when already there, or refused"`
	Error     string `json:"error,omitempty" jsonschema:"why it was not refiled"`
}

// GroupResult is what one group_session call did, one entry per id asked
// about, in the order given.
type GroupResult struct {
	Group    string           `json:"group" jsonschema:"group path asked for; empty is the root"`
	Sessions []GroupedSession `json:"sessions"`
	Failed   int              `json:"failed" jsonschema:"how many were refused"`
}

// GroupSessions files each top-level session in targetIDs under group, an
// existing group path or "" for the root. A refusal is reported in that
// session's entry and does not stop the rest; only a call that can move
// nothing (no ids, or a group that does not exist) is an error.
func (s *Sessions) GroupSessions(sessionID string, targetIDs []string, group string) (GroupResult, error) {
	group = strings.Trim(strings.TrimSpace(group), "/")
	if len(targetIDs) == 0 {
		return GroupResult{}, errors.New("no session ids given")
	}
	runtime, err := s.open()
	if err != nil {
		return GroupResult{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return GroupResult{}, err
	}
	if err := runtime.existingGroup(group); err != nil {
		return GroupResult{}, err
	}
	result := GroupResult{Group: group}
	for _, requested := range targetIDs {
		entry := runtime.groupOne(caller, strings.TrimSpace(requested), group)
		entry.Requested = requested
		if entry.Error != "" {
			result.Failed++
		}
		result.Sessions = append(result.Sessions, entry)
	}
	return result, nil
}

// existingGroup refuses a group the board does not have, rather than making
// it: creating a heading is create_group's job, and a typo should not add
// one. An archived group is refused too, since a live session filed there
// would drop out of the user's list.
func (r *runtime) existingGroup(group string) error {
	if group == "" {
		return nil
	}
	groups, err := r.store.Groups()
	if err != nil {
		return err
	}
	archived := make(map[string]bool, len(groups))
	found := false
	for _, g := range groups {
		archived[g.Name] = g.Archived
		found = found || g.Name == group
	}
	if !found {
		return fmt.Errorf("group %q does not exist; call %s for current paths, or %s to add it",
			group, r.words.ListGroups, r.words.CreateGroup)
	}
	if store.EffectivelyArchived(archived, group) {
		return fmt.Errorf("group %q is archived; restore it on the board first, or pick another from %s", group, r.words.ListGroups)
	}
	return nil
}

func (r *runtime) groupOne(caller store.Session, targetID, group string) GroupedSession {
	fail := func(err error) GroupedSession { return GroupedSession{Error: err.Error()} }
	if targetID == "" {
		return fail(fmt.Errorf("session id is empty; call %s to get one", r.words.ListSessions))
	}
	target, err := r.store.GetAny(targetID)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(fmt.Errorf("session %s does not exist; call %s for current ids", targetID, r.words.ListSessions))
	}
	if err != nil {
		return fail(err)
	}
	if target.ParentID != "" {
		return fail(fmt.Errorf(
			"session %s is nested under session %s and is filed in its group; move %s instead, or, if %s is your own child, release it first with %s",
			target.ID, target.ParentID, target.ParentID, target.ID, r.words.Release))
	}
	entry := GroupedSession{ID: target.ID, Name: target.Name, From: target.Group}
	// Already there is a success, and the row keeps its place: GroupSession
	// appends to the end of the group, which would reorder a list the user
	// arranged for a call that asked for no change.
	if target.Group != group {
		members, err := r.groupMembers(target)
		if err != nil {
			return fail(err)
		}
		if err := r.store.GroupSession(target.ID, group); err != nil {
			if errors.Is(err, store.ErrGroupNotFound) {
				err = fmt.Errorf("group %q no longer exists; call %s for current paths", group, r.words.ListGroups)
			}
			return fail(err)
		}
		entry.Moved = true
		r.relabelGroup(members)
		logging.Info("session refiled by an agent",
			"caller", caller.ID, "callerTool", caller.Tool,
			"session", target.ID, "from", target.Group, "to", group)
	}
	return entry
}

// groupMembers is every row GroupSession refiles with target: itself, the
// rows a migration links it to, and the children of each.
func (r *runtime) groupMembers(target store.Session) ([]string, error) {
	sessions, err := r.store.ListSessions(true)
	if err != nil {
		return nil, err
	}
	top := map[string]bool{target.ID: true}
	for _, sess := range sessions {
		if target.MigrationID != "" && sess.MigrationID == target.MigrationID && sess.ParentID == "" {
			top[sess.ID] = true
		}
	}
	var members []string
	for _, sess := range sessions {
		if top[sess.ID] || top[sess.ParentID] {
			members = append(members, sess.ID)
		}
	}
	return members, nil
}

// relabelGroup gives each refiled row's tmux window the label its new group
// makes, as the board does when a person moves one. The label is cosmetic
// and the move has already landed, so a pane that is gone, or one tmux
// refuses to relabel (an adopted pane), keeps its old label rather than
// failing the call.
func (r *runtime) relabelGroup(ids []string) {
	for _, id := range ids {
		sess, err := r.store.Get(id)
		if err != nil || !r.driver.Exists(id) {
			continue
		}
		_ = r.driver.SetLabel(id, sessionLabel(sess.Group, sess.Name))
	}
}

// FormatGroupResult is one line per session asked about, so a refusal is
// never hidden behind the ones that worked.
func FormatGroupResult(result GroupResult) string {
	lines := make([]string, 0, len(result.Sessions))
	for _, entry := range result.Sessions {
		switch {
		case entry.Error != "":
			lines = append(lines, fmt.Sprintf("not moved %s: %s", entry.Requested, entry.Error))
		case !entry.Moved:
			lines = append(lines, fmt.Sprintf("%s (%s) is already in %s", entry.Name, entry.ID, groupLabel(result.Group)))
		default:
			lines = append(lines, fmt.Sprintf("moved %s (%s) from %s to %s",
				entry.Name, entry.ID, groupLabel(entry.From), groupLabel(result.Group)))
		}
	}
	return strings.Join(lines, "\n")
}
