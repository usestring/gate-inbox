// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

const (
	// The destination comes first because it decides which of the rows under
	// it can answer at all: a worker owns the directory, the routing and the
	// permissions, so a launch there asks only for the CLI, model, name and
	// prompt. The row is drawn only when a worker granted this board remote
	// launch, so a board without one keeps the card it had.
	fieldHost = iota
	// The CLI comes next because it is the only other field that changes what
	// gets launched. Name, directory and prompt all decorate a session that
	// the destination and the tool have already decided the shape of, and
	// opening on the name asked for the one answer the operator most often
	// does not have -- they let the agent name itself -- before the one they
	// always do.
	fieldTool
	// The provider qualifies the CLI: which endpoint it is pointed at. It
	// comes before the model because it decides which models there are. The
	// row is drawn, and focused, only while the selected CLI can run on a
	// configured provider, so a board with none keeps the card it had.
	fieldProvider
	// The model qualifies the CLI and provider above it, so it sits with
	// them rather than among the fields that decorate a session the tool has
	// already shaped.
	fieldModel
	// The effort qualifies the model, for a CLI that takes a reasoning
	// level; the row is drawn, and focused, only for one.
	fieldEffort
	// Whether the session runs with its CLI's permission prompts off, and
	// whether the sessions it spawns do. They qualify the CLI too.
	fieldSkip
	fieldChildrenSkip
	fieldName
	fieldPrompt
	fieldGroup
	// The directory comes last because the group picker above it has already
	// answered it: the common path is to arrive here, see the right directory
	// and press enter. It is also the one field that opens a listing, and last
	// is the only place a listing can grow without pushing the fields under it
	// down the card -- the same reason the group card asks for its path last.
	fieldDir
	fieldCount
)

const (
	gfName = iota
	gfParent
	gfPin
	gfPath
	gfCount
)

type groupOption struct {
	path   string
	depth  int
	sessID string
	name   string
}

type form struct {
	name      textinput.Model
	dir       textinput.Model
	dirAuto   bool
	worktrees *worktreePicker
	recent    recentWorktreeMsg
	// prompt is a composer rather than a plain textarea: a first task is
	// often a screenshot, so the box has to hold pasted images.
	prompt composer
	// toolFilter is the tool field's text entry. The picker is arrowed
	// through as before, but a CLI can also just be typed: the field is a
	// real input so filtering behaves like every other typed field rather
	// than like a bespoke type-ahead that swallows paste and unicode.
	toolFilter textinput.Model
	// model is free text: what a CLI accepts is the CLI's business, and a
	// picker here would need this program to track every vendor's names.
	model textinput.Model
	// skip and childrenSkip become store.Session.SkipPermissions and
	// ChildrenSkipPermissions; both start off.
	skip         bool
	childrenSkip bool
	toolNames    []string
	toolIndex    int
	// hosts are the destinations the card offers besides this machine: the
	// workers configured with a launch token, in name order. Empty hides the
	// row, and with it any choice this board cannot make.
	hosts []string
	// host is the destination the card will launch on, "" for this machine.
	// The tool list follows it: a worker's installed CLIs replace the local
	// ones, and localTools keeps this machine's own selection for the way
	// back.
	host string
	// hostOptions is the selected worker's permitted directory and installed
	// CLIs, nil until its answer lands. hostLoading says the card is still
	// waiting on that answer, and hostErr what the worker said instead.
	hostOptions *sessioncmd.HostLaunchOptions
	hostLoading bool
	hostErr     string
	// hostLaunching says a launch request is already with the worker, so the
	// card does not send a second one.
	hostLaunching bool
	// suggestedHost is the destination placement picked for this card, read
	// only once hostSuggested says it answered ("" is this machine).
	// hostTouched says the operator stepped the row themselves, so a late
	// suggestion leaves their choice alone.
	suggestedHost string
	hostSuggested bool
	hostTouched   bool
	// localTools and localToolIndex are this machine's CLI list and its
	// selection in it, kept while a worker's list is in the row.
	localTools     []string
	localToolIndex int
	groups         []groupOption
	groupIndex     int
	focus          int
	// extra is the fields the extensions add, drawn after the form's own and
	// focused as fieldCount+i.
	extra []extraField
	// account is the subscription a launch is pinned to; empty leaves it to
	// the operator's account routing. Only the inbox-cleared pane sets it.
	account string
	// provider is the provider row's choice, "" for the CLI's default. It
	// is kept by name so changing the CLI never lands it on another
	// provider; a name the new CLI cannot run on reads as the default.
	provider   string
	piProvider string
	// providerSearch is what was typed on the provider row, matched
	// against its choices as it grows. Leaving the row clears it.
	providerSearch string
	// defaults are the providers the build's chooser previews as each CLI's
	// default (formdefault.go), for the model row only.
	defaults map[string]string
	// modelSet and effortSet say the operator typed or arrowed the row, so
	// a new default (another CLI or provider) leaves it alone.
	modelSet  bool
	effort    string
	effortSet bool
	// orderAsked are the provider and CLI pairs whose model order is being
	// asked for, so a card does not ask twice while one is in flight.
	orderAsked map[string]bool
}

// extraField is one field an extension added to the form, and the option
// it is set to.
type extraField struct {
	field  extension.FormField
	choice int
}

func (f extraField) value() string { return f.field.Options[f.choice] }

// focusedExtra is the extension field under the cursor, if it is on one.
func (f *form) focusedExtra() (*extraField, bool) {
	i := f.focus - fieldCount
	if i < 0 || i >= len(f.extra) {
		return nil, false
	}
	return &f.extra[i], true
}

// formExtras is the extensions' fields the form offers for the selected
// CLI: none for a terminal, which the extensions have no say in.
func (m *Model) formExtras() []extraField {
	// A session started on a worker runs that board's own hooks, so the
	// fields this board's extensions added have nothing to answer for.
	if !m.formLocal() || m.isShell(m.selectedToolName()) {
		return nil
	}
	return m.form.extra
}

// extraFields builds the extensions' fields at their defaults.
func extraFields(fields []extension.FormField) []extraField {
	extra := make([]extraField, 0, len(fields))
	for _, field := range fields {
		extra = append(extra, extraField{field: field, choice: max(0, slices.Index(field.Options, field.Default))})
	}
	return extra
}

// formValues is what the extensions' fields are set to, keyed as the
// extensions' hooks key them; nil when there are none.
func (f form) formValues() map[string]string {
	if len(f.extra) == 0 {
		return nil
	}
	values := make(map[string]string, len(f.extra))
	for _, e := range f.extra {
		values[e.field.Key] = e.value()
	}
	return values
}

// cycleExtra steps the focused extension field through its options,
// wrapping at the ends; a toggle's two options make that a flip.
func (m *Model) cycleExtra(delta int) bool {
	e, ok := m.form.focusedExtra()
	if !ok {
		return false
	}
	n := len(e.field.Options)
	e.choice = (e.choice + delta + n) % n
	return true
}

type groupForm struct {
	name     textinput.Model
	path     textinput.Model
	pathAuto bool
	// pin starts every session spawned into the group at path rather than
	// only defaulting to it. See store.PinnedPath.
	pin   bool
	focus int
	// editing is the group this card is editing, empty while it is
	// creating one -- so submit knows whether to add a group or write
	// this one back over the group it opened on.
	editing string
}

// sessionLabel renders a session's identity for the tmux status bar.
func sessionLabel(group, name string) string {
	if group == "" {
		return name
	}
	return group + " · " + name
}

// resolveExistingDir turns raw field input into a usable directory:
// expand ~, fall back when empty, absolutize, and require it to exist.
// The resolved value returns either way so error messages can show it.
func resolveExistingDir(raw, fallback string) (string, bool) {
	dir := expandHome(strings.TrimSpace(raw))
	if dir == "" {
		dir = fallback
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return dir, isDir(dir)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func textField(placeholder string, limit int) textinput.Model {
	in := textinput.New()
	in.Placeholder = placeholder
	in.CharLimit = limit
	return in
}

const (
	// formLabelColumn is the columns before a field value: marker (2),
	// label (9), separator space (1).
	formLabelColumn = formMarkerWidth + formLabelWidth + 1
	// formMarkerWidth is the cursor mark ahead of a label, and
	// formLabelWidth the columns the label itself is padded to. Every card
	// fits its labels in nine.
	formMarkerWidth   = 2
	formLabelWidth    = 9
	formPromptMaxRows = 4
)

const formPromptPlaceholder = "first task (optional)"

func promptField() composer {
	in := textarea.New()
	in.CharLimit = 2000
	in.Placeholder = formPromptPlaceholder
	in.ShowLineNumbers = false
	in.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "> "
		}
		return "  "
	})
	styles := in.Styles()
	styles.Focused.CursorLine = lipgloss.NewStyle()
	in.SetStyles(styles)
	in.SetHeight(1)
	return composer{input: in, maxRows: formPromptMaxRows}
}

// formValueWidth is the columns a field value can occupy inside the card.
func (m *Model) formValueWidth() int {
	return cardInnerWidth(m.cardWidth()) - formLabelColumn
}

// syncFormFieldWidths fits the field widgets to the card so long values
// scroll (inputs) or wrap (prompt) instead of clipping at the card edge.
// Inputs reserve 3 columns: their "> " prompt plus the cursor cell that
// renders past the last character.
func (m *Model) syncFormFieldWidths() {
	inner := m.formValueWidth()
	m.form.name.SetWidth(inner - 3)
	m.form.dir.SetWidth(inner - 3)
	m.form.model.SetWidth(inner - 3)
	// textinput recomputes its scroll window only inside Update/SetValue/
	// SetCursor, so a width change alone would render a stale window until
	// the next keystroke.
	m.form.name.SetCursor(m.form.name.Position())
	m.form.dir.SetCursor(m.form.dir.Position())
	m.form.model.SetCursor(m.form.model.Position())
	m.form.prompt.input.SetWidth(inner)
	// The filter trails the CLI list on its last row, sized to what that row
	// leaves, so focusing the field does not add a row to the card. Only a
	// row too full for even a short filter pushes it onto a row of its own.
	rows := toolPickerRows(m.form.toolNames, "", nil, nil, inner)
	room := inner - lipgloss.Width(rows[len(rows)-1]) - 3
	if room < 4 {
		room = inner - 1
	}
	m.form.toolFilter.SetWidth(min(20, room))
	m.form.toolFilter.SetCursor(m.form.toolFilter.Position())
}

func (m *Model) syncGroupFormFieldWidths() {
	width := m.formValueWidth() - 3
	m.groupForm.name.SetWidth(width)
	m.groupForm.path.SetWidth(width)
	m.groupForm.name.SetCursor(m.groupForm.name.Position())
	m.groupForm.path.SetCursor(m.groupForm.path.Position())
}

// contextGroup is the group the cursor currently sits in: a highlighted
// group row itself, or the group holding a highlighted session.
func (m *Model) contextGroup() string {
	if entry, ok := m.selectedRow(); ok {
		if entry.isGroup {
			return entry.group
		}
		return entry.sess.Group
	}
	return ""
}

// ancestorGroupDir finds the closest configured default path walking up
// from the group to the root; empty when no ancestor has one.
func (m *Model) ancestorGroupDir(group string) string {
	for g := group; g != ""; g = parentGroup(g) {
		if p := m.groupPaths[g]; p != "" && isDir(p) {
			return p
		}
	}
	return ""
}

// groupDefaultDir resolves the working directory for a session in a group:
// the nearest inherited default path, else the current directory.
func (m *Model) groupDefaultDir(group string) string {
	if p := m.ancestorGroupDir(group); p != "" {
		return p
	}
	return workingDir()
}

// shownGroupDir is groupDefaultDir for the rail, which draws it on every
// frame. It takes the last poll pass's word on which paths are gone
// (goneGroupDirs) rather than asking the filesystem itself. A path set since
// that pass counts as there: the board only sets paths it has just found.
func (m *Model) shownGroupDir(group string) string {
	for g := group; g != ""; g = parentGroup(g) {
		if p := m.groupPaths[g]; p != "" && !m.goneGroupDirs[p] {
			return p
		}
	}
	return workingDir()
}

// workingDir is the current directory, or "" when it cannot be read.
func workingDir() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return cwd
}

// goneDirs is the paths, of those given, that are not directories. The poll
// pass works it out for the group paths, so the rail can tell which group
// directories are gone without a stat of its own.
func goneDirs(paths map[string]string) map[string]bool {
	checked := make(map[string]bool, len(paths))
	var gone map[string]bool
	for _, p := range paths {
		if p == "" || checked[p] {
			continue
		}
		checked[p] = true
		if !isDir(p) {
			if gone == nil {
				gone = map[string]bool{}
			}
			gone[p] = true
		}
	}
	return gone
}

// toolDisplayOrder fixes the order tools appear in when creating a session and
// when cycling the quick-spawn tool. Tools outside this list follow, sorted
// alphabetically.
var toolDisplayOrder = []string{"claude", "codex", "opencode"}

// sortedToolNames is every configured agent CLI in picker order. A block
// declaring shell = true is not a CLI to spawn agents with, so it is left
// out; its own key launches it, and a rename still keeps a shell session
// on it.
func sortedToolNames(cfg config.Config) []string {
	names := make([]string, 0, len(cfg.Tools))
	for _, name := range cfg.ToolNames() {
		if !cfg.Tools[name].Shell {
			names = append(names, name)
		}
	}
	rank := make(map[string]int, len(toolDisplayOrder))
	for i, name := range toolDisplayOrder {
		rank[name] = i
	}
	sort.Slice(names, func(i, j int) bool {
		ri, iRanked := rank[names[i]]
		rj, jRanked := rank[names[j]]
		if iRanked && jRanked {
			return ri < rj
		}
		if iRanked != jRanked {
			return iRanked
		}
		return names[i] < names[j]
	})
	return names
}

// enabledToolNames is the create-session picker: configured tools minus any
// the user hid in settings and any not found on PATH, in the order settings
// gave them. Existing sessions keep their tool even when hidden.
func (m *Model) enabledToolNames() []string {
	var out []string
	for _, name := range m.pickerNames() {
		if !m.isShell(name) && !m.toolMissing(name) {
			out = append(out, name)
		}
	}
	return out
}

// pickerNames is what n's box offers: the enabled agent CLIs and, unless it
// was turned off too, the shell block, so a terminal is one pick away rather
// than a different key. Order is the operator's.
func (m *Model) pickerNames() []string {
	hidden := m.hiddenTools()
	var out []string
	for _, name := range m.orderedToolNames() {
		if !hidden[name] {
			out = append(out, name)
		}
	}
	return out
}

// boxNames is what the agent box draws: every configured agent CLI plus the
// shell block, the CLIs turned off in settings among them. A picker that only
// starts something can drop those; the box draws them grayed instead, so a CLI
// turned off reads as one the board still knows rather than one that vanished
// from it.
func (m *Model) boxNames() []string { return m.orderedToolNames() }

// orderedToolNames is every agent CLI plus the shell block, default order
// first -- the agents as sortedToolNames has them, the shell last -- then
// rearranged by the saved order.
func (m *Model) orderedToolNames() []string {
	names := sortedToolNames(m.cfg)
	if shell, _, ok := m.shellTool(); ok {
		names = append(names, shell)
	}
	return orderTools(names, m.toolSettings.order)
}

// orderTools puts the names raw lists first, in its order, and the rest
// after them in the order they came. A saved name no longer configured is
// skipped rather than offered.
func orderTools(names []string, raw string) []string {
	present := make(map[string]bool, len(names))
	for _, name := range names {
		present[name] = true
	}
	out := make([]string, 0, len(names))
	placed := make(map[string]bool, len(names))
	for _, part := range strings.Split(raw, ",") {
		name := strings.TrimSpace(part)
		if present[name] && !placed[name] {
			out = append(out, name)
			placed[name] = true
		}
	}
	for _, name := range names {
		if !placed[name] {
			out = append(out, name)
		}
	}
	return out
}

func (m *Model) formToolSelection() ([]string, int) {
	names := m.pickerNames()
	current := m.defaultTool()
	if current == "" {
		current = firstOf(m.installedOnly(names))
	}
	index := 0
	for i, name := range names {
		if name == current {
			index = i
		}
	}
	return names, index
}

func (m *Model) openForm() tea.Cmd {
	return m.openFormFor(m.contextGroup(), "")
}

func (m *Model) openFormFor(group, tool string) tea.Cmd {
	tools, toolIndex := m.formToolSelection()
	if len(m.installedOnly(tools)) == 0 {
		m.errBar.text = m.noCLIText()
		return nil
	}
	m.leaveReviewsTab(false)

	// Not an example name: a name is the field nobody has to fill in, and one
	// that reads like a suggestion is how "my-session" ended up on rows.
	name := textField("optional: the agent names it", 60)

	dir := textField("", 400)
	prompt := promptField()
	prompt.gen = m.nextComposerGen()
	filter := toolFilterField()
	filter.Focus()

	m.form = form{
		name:       name,
		dir:        dir,
		prompt:     prompt,
		toolFilter: filter,
		dirAuto:    true,
		toolNames:  tools,
		toolIndex:  toolIndex,
		// The destination defaults to this machine; the workers are what the
		// row can step to.
		hosts:          m.launchHostNames(),
		localTools:     tools,
		localToolIndex: toolIndex,
		piProvider:     m.lastPiProvider(),
		model:          textField("default", 60),
		focus:          fieldTool,
		extra:          extraFields(sessionhooks.FormFields()),
	}
	m.errBar.text = ""
	if tool != "" {
		m.selectTool(tool)
	}
	m.syncFormFieldWidths()
	m.rebuildGroupOptions(group)
	m.form.dir.SetValue(m.groupDefaultDir(m.selectedGroupPath()))
	m.pathSugg.reset()
	m.previewFormDefaults()
	m.applyFormDefaults()
	m.mode = modeForm
	return tea.Batch(m.lookupRecentWorktree(), m.formOrderCmd(), m.formSuggestHostCmd())
}

func (m *Model) selectedGroupPath() string {
	if m.form.groupIndex >= 0 && m.form.groupIndex < len(m.form.groups) {
		return m.form.groups[m.form.groupIndex].path
	}
	return ""
}

// selectParentOption builds the picker with a group's own parent selected.
// The picker leaves archived groups out, so an archived parent has to be
// put back: without it the picker would open on the root and saving would
// move the group there without having been asked to.
func (m *Model) selectParentOption(parent string) {
	m.rebuildGroupOptions(parent)
	if parent == "" || m.selectedGroupPath() == parent {
		return
	}
	m.form.groups = append(m.form.groups, groupOption{
		path:  parent,
		depth: strings.Count(parent, "/") + 1,
	})
	m.form.groupIndex = len(m.form.groups) - 1
}

// rebuildGroupOptions flattens the group tree into picker rows.
// Index 0 is always the root; selectPath moves the highlight when given.
func (m *Model) rebuildGroupOptions(selectPath string) {
	paths := groupClosure(m.groups, m.sessions)
	for path := range paths {
		if m.groupEffectivelyArchived(path) {
			delete(paths, path)
		}
	}
	children := childIndex(paths, m.groups)

	options := []groupOption{{path: "", depth: 0}}
	var walk func(path string, depth int)
	walk = func(path string, depth int) {
		options = append(options, groupOption{path: path, depth: depth})
		for _, child := range children[path] {
			walk(child, depth+1)
		}
	}
	for _, root := range children[""] {
		walk(root, 1)
	}

	m.form.groups = options
	m.form.groupIndex = 0
	for i, opt := range options {
		if selectPath != "" && opt.path == selectPath {
			m.form.groupIndex = i
			return
		}
	}
}

func (m *Model) handleFormKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.form.worktrees != nil {
		return m, m.handleWorktreePickerKey(msg)
	}
	if msg.Code == tea.KeyF2 && msg.Mod == 0 {
		return m, m.openWorktreePicker()
	}
	if msg.Code == tea.KeyF4 && msg.Mod == 0 && m.hasRecentWorktree() {
		m.useRecentWorktree()
		return m, nil
	}
	dirSuggesting := m.form.focus == fieldDir && m.pathSugg.active()
	dirCapturing := m.form.focus == fieldDir && m.pathSugg.capturing()
	promptFocused := m.form.focus == fieldPrompt
	switch msg.String() {
	case "esc":
		if dirCapturing {
			m.pathSugg.reset()
			return m, nil
		}
		// The form is gone, and with it the only text naming the images it
		// was holding.
		m.form.prompt.release()
		m.mode = modeList
		return m, nil
	case "tab":
		if dirCapturing {
			m.applyPathSuggestion()
			return m, nil
		}
		m.formFocus(1)
		return m, nil
	case "shift+tab":
		m.formFocus(-1)
		return m, nil
	case "up":
		if promptFocused {
			if cmd, stepped := m.form.prompt.stepRow(msg); stepped {
				return m, cmd
			}
		}
		if dirSuggesting {
			if !m.pathSugg.move(-1) {
				m.formFocus(-1)
			}
		} else {
			m.formFocus(-1)
		}
		return m, nil
	case "down":
		if promptFocused {
			if cmd, stepped := m.form.prompt.stepRow(msg); stepped {
				return m, cmd
			}
		}
		if dirSuggesting {
			if !m.pathSugg.move(1) {
				m.formFocus(1)
			}
		} else {
			m.formFocus(1)
		}
		return m, nil
	case "left":
		if m.form.focus == fieldDir && m.pathSugg.browsing {
			m.ascendPath()
			return m, nil
		}
		if m.form.focus == fieldHost {
			return m, m.cycleHost(-1)
		}
		if m.form.focus == fieldTool {
			m.cycleTool(-1)
			return m, nil
		}
		if m.form.focus == fieldGroup {
			return m, m.moveGroupCursor(-1)
		}
		if m.cycleModel(-1) || m.cycleEffort(-1) || m.cycleProvider(-1) || m.flipSkip() || m.cycleExtra(-1) {
			return m, nil
		}
	case "right":
		if m.form.focus == fieldDir && m.pathSugg.browsing {
			m.descendPath()
			return m, nil
		}
		if m.form.focus == fieldHost {
			return m, m.cycleHost(1)
		}
		if m.form.focus == fieldTool {
			m.cycleTool(1)
			return m, nil
		}
		if m.form.focus == fieldGroup {
			return m, m.moveGroupCursor(1)
		}
		if m.cycleModel(1) || m.cycleEffort(1) || m.cycleProvider(1) || m.flipSkip() || m.cycleExtra(1) {
			return m, nil
		}
	case "space":
		if m.flipSkip() || m.cycleExtra(1) {
			return m, nil
		}
	case "enter":
		if dirSuggesting && m.pathSugg.chosen {
			m.commitPathSuggestion()
			return m, nil
		}
		return m.submitForm()
	}

	if promptFocused {
		if cmd, handled := m.composerKey(composerForm, msg); handled {
			return m, cmd
		}
	}

	var cmd tea.Cmd
	switch m.form.focus {
	case fieldTool:
		m.form.toolFilter, cmd = m.form.toolFilter.Update(msg)
		m.snapToolToFilter()
	case fieldModel:
		before := m.form.model.Value()
		m.form.model, cmd = m.form.model.Update(msg)
		if m.form.model.Value() != before {
			m.form.modelSet = true
		}
	case fieldProvider:
		m.searchFormProvider(msg)
	case fieldName:
		m.form.name, cmd = m.form.name.Update(msg)
	case fieldDir:
		m.form.dir, cmd = m.form.dir.Update(msg)
		m.form.dirAuto = false
		m.pathSugg.recompute(m.form.dir.Value())
	case fieldPrompt:
		cmd = m.form.prompt.typeKey(msg)
	}
	return m, cmd
}

// moveGroupCursor moves within the expanded group picker, wrapping at the
// ends; a delta of 0 re-resolves the dependent defaults in place.
func (m *Model) moveGroupCursor(delta int) tea.Cmd {
	count := len(m.form.groups)
	if count == 0 {
		return nil
	}
	m.form.groupIndex = (m.form.groupIndex + delta + count) % count
	if m.mode == modeForm && m.form.dirAuto {
		m.form.dir.SetValue(m.groupDefaultDir(m.selectedGroupPath()))
		return m.lookupRecentWorktree()
	}
	if m.mode == modeGroupForm && m.groupForm.pathAuto {
		m.groupForm.path.SetValue(m.ancestorGroupDir(m.selectedGroupPath()))
	}
	return nil
}

// flipSkip toggles the focused skip-permissions field, if it is on one.
func (m *Model) flipSkip() bool {
	switch m.form.focus {
	case fieldSkip:
		m.form.skip = !m.form.skip
	case fieldChildrenSkip:
		m.form.childrenSkip = !m.form.childrenSkip
	default:
		return false
	}
	return true
}

// formSkipSupported reports whether the selected CLI can be launched with
// its permission prompts off; the card says so rather than hiding the field.
func (m *Model) formSkipSupported() bool {
	return launch.SkipsPermissions(m.selectedToolName(), m.cfg.Tools[m.selectedToolName()])
}

func (m *Model) formFocus(delta int) {
	m.form.providerSearch = ""
	m.pathSugg.reset()
	total := fieldCount + len(m.formExtras())
	m.form.focus = (m.form.focus + delta + total) % total
	step := 1
	if delta < 0 {
		step = -1
	}
	// The CLI, model, name and prompt rows are always on the card, so this
	// lands on one of them however many of the rest are drawn.
	for !m.formFieldShown(m.form.focus) {
		m.form.focus = (m.form.focus + step + total) % total
	}
	m.form.name.Blur()
	m.form.dir.Blur()
	m.form.prompt.input.Blur()
	m.form.toolFilter.Blur()
	m.form.model.Blur()
	// The filter has already done its work -- the selection snapped to it --
	// so it is dropped on the way out rather than left as text the card no
	// longer draws. Otherwise a filter typed and tabbed past would sit
	// invisible on the field and still be the thing submit refuses over.
	m.form.toolFilter.SetValue("")
	switch m.form.focus {
	case fieldTool:
		m.form.toolFilter.Focus()
	case fieldModel:
		m.form.model.Focus()
	case fieldName:
		m.form.name.Focus()
	case fieldDir:
		m.form.dir.Focus()
		m.pathSugg.browse(m.form.dir.Value())
	case fieldPrompt:
		m.form.prompt.input.Focus()
	}
}

// toolFilterField is the tool picker's typing box. It carries no prompt
// because it renders inline after the picker's own arrows, and no
// placeholder, because an empty filter is the normal state rather than an
// unfilled one.
func toolFilterField() textinput.Model {
	in := textinput.New()
	in.Prompt = ""
	in.CharLimit = 40
	in.SetWidth(20)
	return in
}

// matchTools narrows the picker to the CLIs the typed text names. Prefix
// matches come first so "co" lands on codex rather than on opencode, which
// only contains those letters; an empty filter matches everything, in the
// configured display order.
func matchTools(names []string, filter string) []string {
	filter = strings.ToLower(strings.TrimSpace(filter))
	if filter == "" {
		return names
	}
	var prefix, contains []string
	for _, name := range names {
		lower := strings.ToLower(name)
		switch {
		case strings.HasPrefix(lower, filter):
			prefix = append(prefix, name)
		case strings.Contains(lower, filter):
			contains = append(contains, name)
		}
	}
	return append(prefix, contains...)
}

func (m *Model) formToolMatches() []string {
	names := m.form.toolNames
	// A worker lists the CLIs it has installed, so this machine's PATH says
	// nothing about them.
	if m.formLocal() {
		names = m.installedOnly(names)
	}
	return matchTools(names, m.form.toolFilter.Value())
}

// selectedToolName is the CLI the form would launch, empty only when nothing
// is configured.
func (m *Model) selectedToolName() string {
	if m.form.toolIndex >= 0 && m.form.toolIndex < len(m.form.toolNames) {
		return m.form.toolNames[m.form.toolIndex]
	}
	return ""
}

func (m *Model) selectTool(name string) {
	for i, candidate := range m.form.toolNames {
		if candidate == name {
			from := m.formTargetProvider()
			m.form.toolIndex = i
			m.refitModel(from)
			m.applyFormDefaults()
			return
		}
	}
}

// snapToolToFilter keeps the selection on the best match for what has been
// typed, so enter creates against the CLI the field is showing without the
// operator confirming the filter first.
//
// Two states deliberately leave the selection alone. A filter that matches
// nothing would otherwise silently launch something the operator never named;
// the field says there is no match instead, and submit refuses. And a filter
// backspaced empty means they gave up on typing, not that they asked for the
// first CLI in the list -- snapping there would throw away both the settings
// default the card opened on and anything they had arrowed to.
func (m *Model) snapToolToFilter() {
	if strings.TrimSpace(m.form.toolFilter.Value()) == "" {
		return
	}
	if matches := m.formToolMatches(); len(matches) > 0 {
		m.selectTool(matches[0])
	}
}

// cycleTool steps through the CLIs the filter allows, wrapping at the ends.
func (m *Model) cycleTool(delta int) {
	matches := m.formToolMatches()
	if len(matches) == 0 {
		return
	}
	at := 0
	current := m.selectedToolName()
	for i, name := range matches {
		if name == current {
			at = i
		}
	}
	m.selectTool(matches[(at+delta+len(matches))%len(matches)])
}

// formSpawnDir is the directory the form would launch in, resolved the
// same way submit resolves it.
func (m *Model) formSpawnDir() string {
	cwd, _ := os.Getwd()
	dir, _ := resolveExistingDir(m.form.dir.Value(), cwd)
	return dir
}

func (m *Model) submitForm() (tea.Model, tea.Cmd) {
	if !m.formLocal() {
		return m, m.submitFormOnHost()
	}
	if len(m.form.toolNames) == 0 {
		m.errBar.text = "no tools configured"
		m.mode = modeList
		return m, nil
	}
	if len(m.formToolMatches()) == 0 {
		m.errBar.text = m.noMatchText(m.form.toolNames, m.form.toolFilter.Value())
		return m, nil
	}
	toolName := m.selectedToolName()
	if m.toolMissing(toolName) {
		m.errBar.text = m.noMatchText(m.form.toolNames, toolName)
		return m, nil
	}
	if m.isShell(toolName) {
		return m.submitFormTerminal(toolName)
	}
	if m.form.prompt.pasting() {
		m.errBar.text = "still reading the pasted image - try again in a moment"
		return m, nil
	}

	name := strings.TrimSpace(m.form.name.Value())
	autoNamed := name == ""
	if autoNamed {
		name = toolName + "-" + newID()[:4]
	}
	cwd, _ := os.Getwd()
	dir, ok := resolveExistingDir(m.form.dir.Value(), cwd)
	if !ok {
		m.errBar.text = "working directory does not exist: " + dir
		return m, nil
	}
	group := m.selectedGroupPath()
	// Chips become the paths of the images they stand for, so a first task
	// reaches the agent with its screenshot named where it was pasted.
	prompt := m.form.prompt.message()
	if strings.HasPrefix(prompt, "-") {
		m.errBar.text = `prompt cannot start with "-": the tool would read it as a flag`
		return m, nil
	}

	if m.form.skip && !m.formSkipSupported() {
		m.errBar.text = toolName + " has no skip-permissions flag: turn skip permissions off or pick another CLI"
		return m, nil
	}

	values := m.form.formValues()
	perms := skipPermissions{self: m.form.skip, children: m.form.childrenSkip}
	var id string
	spawn := func() error {
		var err error
		id, err = m.spawnSessionWith(toolName, m.formModel(), m.formEffort(), name, dir, group, prompt, autoNamed, store.SourceUser, values, perms, m.form.account, m.formProvider())
		if err == nil {
			m.rememberRecentWorktree(dir)
		}
		return err
	}
	if err := spawn(); err != nil {
		// A spawn the hint dialog refused takes the form off screen with
		// it; the dialog releases its images once no install can still
		// spawn it. An error reported in the bar leaves the form up, and
		// the prompt still names them.
		m.reportLaunchError(err, spawn)
		return m, nil
	}
	// New sessions start as starting, which attention excludes; clear so
	// the row the form just created is on screen.
	m.statusFilter = statusFilterAll
	m.toolFilter = ""
	// Set before focusing, not instead of it: this is where a focus that
	// refuses -- a row filtered off the tree, a pane already gone -- leaves
	// the operator, and it must not be the form.
	m.mode = modeList
	// The extensions hear of it before the board focuses the new pane, so
	// one that opens a view of its own on the session gets there first,
	// and the board leaves the operator in that view instead.
	if m.formSpawned(id, values) {
		m.rebuildRows()
		m.focusSession(id)
		return m, m.refreshCmd()
	}
	return m.landInNewSession(id)
}

func (m *Model) submitFormTerminal(toolName string) (tea.Model, tea.Cmd) {
	if m.form.prompt.pasting() {
		m.errBar.text = "still reading the pasted image - try again in a moment"
		return m, nil
	}
	if strings.TrimSpace(m.form.prompt.message()) != "" {
		m.errBar.text = "a terminal takes no prompt: clear it or pick a CLI"
		return m, nil
	}
	if strings.TrimSpace(m.form.model.Value()) != "" {
		m.errBar.text = "a terminal takes no model: clear it or pick a CLI"
		return m, nil
	}
	if m.form.skip || m.form.childrenSkip {
		m.errBar.text = "a terminal has no permissions to skip: turn them off or pick a CLI"
		return m, nil
	}
	name := strings.TrimSpace(m.form.name.Value())
	if name == "" {
		name = toolName + "-" + newID()[:4]
	}
	cwd, _ := os.Getwd()
	dir, ok := resolveExistingDir(m.form.dir.Value(), cwd)
	if !ok {
		m.errBar.text = "working directory does not exist: " + dir
		return m, nil
	}
	group := m.selectedGroupPath()
	tool := m.cfg.Tools[toolName]
	id := newID()
	if err := m.launchNewSession(store.Session{
		ID:         id,
		Name:       name,
		Tool:       toolName,
		Cwd:        dir,
		Group:      group,
		NameSource: store.SourceUser,
		Status:     status.Starting,
	}, tool, tool.Command); err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	m.rememberRecentWorktree(dir)
	m.statusFilter = statusFilterAll
	m.toolFilter = ""
	m.mode = modeList
	return m.landInNewSession(id)
}

// formSpawned tells the extensions that id was spawned from the form with
// values, and reports whether one of them opened a view of its own while
// it was told.
func (m *Model) formSpawned(id string, values map[string]string) bool {
	if len(values) == 0 {
		return false
	}
	for _, sess := range m.sessions {
		if sess.ID == id {
			before := m.extensionViewsOpened()
			sessionhooks.FormSpawned(sess, values)
			return m.extensionViewsOpened() != before
		}
	}
	return false
}

// extensionViewsOpened counts the views extensions have opened: those noted
// through noteExtensionViewOpened, and every UIHost.Open the bridge took,
// counted when it was called rather than when the view reaches the board.
func (m *Model) extensionViewsOpened() uint64 {
	n := m.extensionViews
	if m.extBridge != nil {
		n += uint64(m.extBridge.opened())
	}
	return n
}

// noteExtensionViewOpened records that an extension opened a view of its
// own on the board. Whatever lets an extension open a view calls it, so a
// spawn from the form knows to leave the operator in that view rather than
// focus the new pane over it.
func (m *Model) noteExtensionViewOpened() { m.extensionViews++ }

// spawnSession creates the tmux session and its store record for both
// the New Session form and quick spawn. autoNamed marks sessions whose
// name is a generated placeholder; those are asked to rename once.
// Custom-named sessions only get a short note that rename is available later.
func (m *Model) spawnSession(toolName, name, dir, group, prompt string, autoNamed bool) error {
	_, err := m.spawnSessionAs(toolName, "", name, dir, group, prompt, autoNamed, store.SourceUser)
	return err
}

// formModel is the model the card asks for, empty for the CLI's default.
func (m *Model) formModel() string { return strings.TrimSpace(m.form.model.Value()) }

// formRow is the card's provider row for its selected CLI.
func (m *Model) formRow() providerRow {
	return m.providerRow(m.selectedToolName(), m.form.defaults, &m.form.provider, &m.form.piProvider)
}

// formTargetProvider is the provider the card's launch would run on: the
// row's choice, or for the default the tool block's provider, else the one
// the build's chooser previews (previewFormDefaults). "" for the own login,
// or for a default nothing names.
func (m *Model) formTargetProvider() string { return m.formRow().target() }

// formModelOptions are the models the model row steps through: the target
// provider's, in the order an extension suggests when one does, after "" for
// the default the launch resolves (the CLI's own, or the provider's first
// for a provider picked by name). Nil when there is no provider or it lists
// none, and the row is free text alone.
func (m *Model) formModelOptions() []string {
	models := m.cfg.Providers[m.formTargetProvider()].Models
	if len(models) == 0 {
		return nil
	}
	return append([]string{""}, orderedFirst(models, m.formOrder())...)
}

// cycleModel steps the model row through the target provider's models, if
// it is focused and holds one of them or nothing. A name typed by hand is
// text being edited, so the arrows move the caret through it instead.
func (m *Model) cycleModel(delta int) bool {
	if m.form.focus != fieldModel {
		return false
	}
	options := m.formModelOptions()
	i := slices.Index(options, m.formModel())
	if i < 0 {
		return false
	}
	m.form.model.SetValue(options[(i+delta+len(options))%len(options)])
	m.form.model.CursorEnd()
	m.form.modelSet = true
	return true
}

// refitModel clears a model the card took from provider from's list when
// the card's new target does not serve it: another provider that lists
// other models, or the CLI's own login when that login does not serve it
// either. A name typed by hand, or one the new target serves, stays.
func (m *Model) refitModel(from string) {
	model := m.formModel()
	to := m.formTargetProvider()
	if model == "" || from == to || !slices.Contains(m.cfg.Providers[from].Models, model) {
		return
	}
	if to != "" {
		if models := m.cfg.Providers[to].Models; len(models) == 0 || slices.Contains(models, model) {
			return
		}
	} else {
		name := m.selectedToolName()
		if providers.OffModel(m.cfg, name, m.cfg.Tools[name], from, model) != "" {
			return
		}
	}
	// The pick no longer fits, so the row goes back to taking the default.
	m.form.model.SetValue("")
	m.form.modelSet = false
}

// viewModelField draws the model input and, under it while it holds one of
// the target provider's models or nothing, the arrows that step it through
// them. The input fills its row, so the hint takes a line of its own.
func (m *Model) viewModelField() string {
	view := m.form.model.View()
	var hints []string
	// A preselected model is the tool block's default, while the operator
	// has left it. Said first: a narrow card cuts the line's end.
	if d := m.formDefault(); !m.form.modelSet && d.Model != "" && d.Model == m.formModel() {
		hints = append(hints, "your default")
	}
	if options := m.formModelOptions(); len(options) > 0 && slices.Contains(options, m.formModel()) {
		hint := fmt.Sprintf("\u25c2 \u25b8 %d from %s", len(options)-1, m.formProviderLabel(m.formTargetProvider()))
		if len(m.formOrder()) > 0 {
			hint += ", suggested first"
		}
		hints = append(hints, hint)
	}
	if len(hints) == 0 {
		return view
	}
	return view + "\n" + subtleStyle.Render(strings.Join(hints, " \u00b7 "))
}

// spawnSessionAs is spawnSession with the provenance of the name spelled out,
// and the id of what it created. A name the manager derived rather than took
// from anybody is the one kind the naming pass may replace, so the instant
// spawn -- whose name is a stand-in until the agent's own conversation title
// lands -- is the caller that says so.

// formProviderOptions are the values the provider row can hold for the
// selected CLI (providerRow.options); nil when it can run on none.
func (m *Model) formProviderOptions() []string { return m.formRow().options() }

func (m *Model) formShowsProvider() bool { return len(m.formProviderOptions()) > 0 }

// formProvider is the provider the card asks for: a name, providers.None,
// or "" for the CLI's default.
func (m *Model) formProvider() string { return m.formRow().provider() }

// cycleProvider steps the provider row (providerRow.step), if it is
// focused.
func (m *Model) cycleProvider(delta int) bool {
	if m.form.focus != fieldProvider {
		return false
	}
	m.form.providerSearch = ""
	row := m.formRow()
	next, ok := row.step(delta)
	if !ok {
		return false
	}
	from := row.target()
	*row.chosen = next
	m.refitModel(from)
	m.applyFormDefaults()
	return true
}

// searchFormProvider folds one typed key into the provider row's search and
// steps the row to the choice it matches, as cycleProvider does for arrows.
func (m *Model) searchFormProvider(msg tea.KeyPressMsg) {
	buf, ok := rowSearchKey(m.form.providerSearch, msg)
	if !ok {
		return
	}
	m.form.providerSearch = buf
	if buf == "" {
		return
	}
	row := m.formRow()
	next, ok := row.search(buf)
	if !ok {
		return
	}
	from := row.target()
	*row.chosen = next
	m.refitModel(from)
	m.applyFormDefaults()
}

// formProviderLabel is what the row shows for target.
func (m *Model) formProviderLabel(target string) string { return m.formRow().label(target) }

// viewProviderField draws the provider row (providerRow.view).
func (m *Model) viewProviderField() string { return m.formRow().view() }

func (m *Model) spawnSessionAs(toolName, model, name, dir, group, prompt string, autoNamed bool, nameSource string) (string, error) {
	return m.spawnSessionWith(toolName, model, "", name, dir, group, prompt, autoNamed, nameSource, nil, skipPermissions{}, "", "")
}

// skipPermissions is the new-session card's two permission toggles: for the
// session itself, and the default for the sessions it spawns.
type skipPermissions struct{ self, children bool }

// spawnSessionWith is spawnSessionAs carrying the values of the extensions'
// form fields, which only the new-session form has. provider is the one the
// form's provider row asks for: a name, providers.None, or "" for the
// default.
func (m *Model) spawnSessionWith(toolName, model, effort, name, dir, group, prompt string, autoNamed bool, nameSource string, form map[string]string, perms skipPermissions, named, provider string) (string, error) {
	tool := m.cfg.Tools[toolName]
	tool = launch.WithLaunchOverlap(tool, storedExperiment(m.store, store.LaunchOverlapSetting))
	id := newID()
	ready, haveReady := m.claimReadyAgent(tool)
	if haveReady {
		// The board id and conversation id the agent started under, so the
		// choosers below and every hook it has run all name the one session.
		id = ready.ID
	}
	warning, providerNote := "", ""
	requested := provider
	provider, model, fallbackFrom, err := providers.ForLaunch(m.cfg, toolName, tool, provider, model, named,
		extension.ProviderRequest{SessionID: id, Reason: extension.LaunchSpawn}, func(why string) { providerNote = why })
	if err != nil {
		return "", err
	}
	account := ""
	if provider == "" {
		account, err = accounts.Select(m.store, tool, named, accounts.Request{SessionID: id, ToolName: toolName, Reason: extension.LaunchSpawn, Warn: func(why string) { warning = why }})
		if err != nil {
			return "", err
		}
		warning = accounts.OnOwnLogin(warning, account)
	}
	tool = m.cfg.Naming.LaunchTool(tool)
	if autoNamed && !m.cfg.Naming.Asks() {
		nameSource = store.SourceDerived
	}
	row := func(plan launch.Plan) store.Session {
		return store.Session{
			ID:         id,
			Name:       name,
			Tool:       toolName,
			Cwd:        dir,
			Group:      group,
			NameSource: nameSource,
			Model:      plan.Model,
			// Kept on the row, which every launch reads it from, so the session
			// comes back at it after a revive or a wake (launch.WithEffort).
			Effort:                  effort,
			Account:                 plan.Account,
			Provider:                provider,
			FallbackFrom:            fallbackFrom,
			SkipPermissions:         perms.self,
			ChildrenSkipPermissions: perms.children,
			// Starting until the agent first draws to its pane, so the row shows
			// a launch state immediately; the poller flips it to the real status.
			Status:         status.Starting,
			AgentSessionID: plan.AgentSessionID,
			PendingInputs:  plan.PendingInputs,
			LaunchPrompt:   plan.LaunchPrompt,
		}
	}
	var sess store.Session
	took := false
	if haveReady {
		took, err = m.launchReady(ready, tool, readyLaunch{
			toolName: toolName, model: model, account: account, provider: provider,
			prompt: prompt, autoNamed: autoNamed, form: form, row: row,
		})
		if err != nil {
			return "", err
		}
		if took {
			sess, _ = m.sessionByID(id)
		} else {
			id = newID()
		}
	}
	if !took {
		plan, err := launch.Assemble(toolName, tool, prompt, "", autoNamed, model, account)
		if err != nil {
			return "", err
		}
		sess = row(plan)
		if err := m.launchNewSessionWith(sess, tool, plan.Command, form); err != nil {
			return "", err
		}
	}
	m.touchReadyDemand(tool, sess)
	// The CLI is remembered once the launch has actually happened, so a
	// spawn that failed does not move the box the next one opens on.
	m.rememberTool(toolName)
	if isPiTool(toolName, tool) {
		m.rememberPiProvider(requested)
	}
	// An agent asked to name the session may take a turn to answer. Show the
	// task in the row during that wait.
	if autoNamed && m.cfg.Naming.Asks() {
		if m.awaitedRenames == nil {
			m.awaitedRenames = map[string]awaitedRename{}
		}
		m.awaitedRenames[id] = awaitedRename{generated: name, prompt: prompt}
	}
	switch {
	case warning != "":
		m.errBar.text = warning
	case providerNote != "":
		m.errBar.text = providerNote
	}
	return id, nil
}

// dir is the directory the pane opens in. effort is the level picked for
// the session, "" for the tool's default (launch.WithEffort).
func (m *Model) buildLaunch(toolName string, tool config.Tool, baseCommand, dir, id, model, effort, account, provider string, skip bool, contributed map[string]string) (string, map[string]string, error) {
	baseCommand = launch.WithEffort(toolName, tool, baseCommand, effort)
	baseCommand, err := launch.WithSkipPermissions(toolName, tool, baseCommand, dir, skip)
	if err != nil {
		return "", nil, err
	}
	return launch.Environment(m.hooks, toolName, tool, baseCommand, id, model, account, provider, skip, contributed)
}

func (m *Model) openGroupForm() {
	name := textField("group-name", 60)
	name.Focus()
	m.groupForm = groupForm{
		name:     name,
		path:     textField("default working directory", 400),
		pathAuto: true,
		focus:    gfName,
	}
	m.rebuildGroupOptions(m.contextGroup())
	m.groupForm.path.SetValue(m.groupDefaultDir(m.selectedGroupPath()))
	m.syncGroupFormFieldWidths()
	m.pathSugg.reset()
	m.mode = modeGroupForm
	m.errBar.text = ""
}

// openGroupEditForm opens the group card on a group that already exists.
// The path field carries the group's own default rather than an inherited
// one, and the parent picker drops the group's own subtree: a group cannot
// be filed under itself.
func (m *Model) openGroupEditForm(group string) {
	name := textField("group-name", 60)
	name.SetValue(baseName(group))
	name.CursorEnd()
	name.Focus()
	path := textField("default working directory", 400)
	value := m.groupPaths[group]
	if value == "" {
		value = m.groupDefaultDir(group)
	}
	path.SetValue(value)
	path.CursorEnd()
	// pathAuto stays false: the value is the group's own, so re-picking a
	// parent must not overwrite it with that parent's default.
	m.groupForm = groupForm{
		name:    name,
		path:    path,
		pin:     m.pinnedGroups[group],
		focus:   gfName,
		editing: group,
	}
	m.selectParentOption(parentGroup(group))
	m.pruneMoveTargets(group)
	m.syncGroupFormFieldWidths()
	m.pathSugg.reset()
	m.mode = modeGroupForm
	m.errBar.text = ""
}

func (m *Model) handleGroupFormKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	pathSuggesting := m.groupForm.focus == gfPath && m.pathSugg.active()
	pathCapturing := m.groupForm.focus == gfPath && m.pathSugg.capturing()
	switch msg.String() {
	case "esc":
		if pathCapturing {
			m.pathSugg.reset()
			return m, nil
		}
		m.mode = modeList
		return m, nil
	case "tab":
		if pathCapturing {
			m.applyPathSuggestion()
			return m, nil
		}
		m.groupFormFocus(1)
		return m, nil
	case "shift+tab":
		m.groupFormFocus(-1)
		return m, nil
	case "up":
		if pathSuggesting {
			if !m.pathSugg.move(-1) {
				m.groupFormFocus(-1)
			}
		} else {
			m.groupFormFocus(-1)
		}
		return m, nil
	case "down":
		if pathSuggesting {
			if !m.pathSugg.move(1) {
				m.groupFormFocus(1)
			}
		} else {
			m.groupFormFocus(1)
		}
		return m, nil
	case "left":
		if m.groupForm.focus == gfPath && m.pathSugg.browsing {
			m.ascendPath()
			return m, nil
		}
		if m.groupForm.focus == gfParent {
			m.moveGroupCursor(-1)
			return m, nil
		}
		if m.groupForm.focus == gfPin {
			m.groupForm.pin = !m.groupForm.pin
			return m, nil
		}
	case "right":
		if m.groupForm.focus == gfPath && m.pathSugg.browsing {
			m.descendPath()
			return m, nil
		}
		if m.groupForm.focus == gfParent {
			m.moveGroupCursor(1)
			return m, nil
		}
		if m.groupForm.focus == gfPin {
			m.groupForm.pin = !m.groupForm.pin
			return m, nil
		}
	case "space":
		if m.groupForm.focus == gfPin {
			m.groupForm.pin = !m.groupForm.pin
			return m, nil
		}
	case "enter":
		if pathSuggesting && m.pathSugg.chosen {
			m.commitPathSuggestion()
			return m, nil
		}
		return m.submitGroupForm()
	}

	var cmd tea.Cmd
	switch m.groupForm.focus {
	case gfName:
		m.groupForm.name, cmd = m.groupForm.name.Update(msg)
	case gfPath:
		m.groupForm.path, cmd = m.groupForm.path.Update(msg)
		m.groupForm.pathAuto = false
		m.pathSugg.recompute(m.groupForm.path.Value())
	}
	return m, cmd
}

func (m *Model) groupFormFocus(delta int) {
	m.pathSugg.reset()
	m.groupForm.focus = (m.groupForm.focus + delta + gfCount) % gfCount
	m.groupForm.name.Blur()
	m.groupForm.path.Blur()
	switch m.groupForm.focus {
	case gfName:
		m.groupForm.name.Focus()
	case gfPath:
		m.groupForm.path.Focus()
		m.pathSugg.browse(m.groupForm.path.Value())
	}
}

func (m *Model) submitGroupForm() (tea.Model, tea.Cmd) {
	name := strings.TrimSpace(m.groupForm.name.Value())
	name = strings.ReplaceAll(name, "/", "-")
	if name == "" {
		m.errBar.text = "group name cannot be empty"
		return m, nil
	}
	parent := m.selectedGroupPath()
	full := name
	if parent != "" {
		full = parent + "/" + name
	}
	path, ok := resolveExistingDir(m.groupForm.path.Value(), m.groupDefaultDir(parent))
	if !ok {
		m.errBar.text = "default path does not exist: " + path
		return m, nil
	}
	if old := m.groupForm.editing; old != "" {
		return m.saveGroupEdit(old, full, path)
	}
	pin := m.groupForm.pin
	if err := m.queueWrite(func(st *store.Store) error {
		if err := st.AddGroup(full, path); err != nil {
			return err
		}
		return st.SetGroupPinPath(full, pin)
	}); err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	m.showPin(full, pin)
	m.materializeGroupsLocal([]string{full})
	if m.groupPaths == nil {
		m.groupPaths = map[string]string{}
	}
	m.groupPaths[full] = path
	for group := parent; group != ""; group = parentGroup(group) {
		delete(m.collapsed, group)
	}
	m.persistCollapsed()
	m.search = ""
	m.searching = false
	m.showArchived = false
	m.hideEmptyGroups = false
	m.statusFilter = statusFilterAll
	m.toolFilter = ""
	m.errBar.text = ""
	m.mode = modeList
	m.rebuildRows()
	m.focusGroupRow(full)
	return m, m.refreshCmd()
}

// saveGroupEdit writes the card back onto a group that already exists. A
// changed name or parent moves the whole subtree, and the default path is
// set on wherever it lands.
func (m *Model) saveGroupEdit(old, full, path string) (tea.Model, tea.Cmd) {
	pin := m.groupForm.pin
	if err := m.queueWrite(func(st *store.Store) error {
		if full != old {
			if err := st.RenameGroup(old, full); err != nil {
				return err
			}
		}
		// CreateGroup upserts, so it doubles as the default-path setter.
		if err := st.CreateGroup(full, path); err != nil {
			return err
		}
		return st.SetGroupPinPath(full, pin)
	}); err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	m.showPin(full, pin)
	m.renameGroupLocally(old, full, path)
	// A group moved under a folded parent would otherwise vanish from the
	// list the moment it was saved.
	for group := parentGroup(full); group != ""; group = parentGroup(group) {
		delete(m.collapsed, group)
	}
	m.persistCollapsed()
	m.errBar.text = ""
	m.mode = modeList
	m.rebuildRows()
	m.focusGroupRow(full)
	return m, tea.Batch(m.refreshCmd(), m.relabelSubtree(full))
}

// showPin puts the card's pin into the local view, so the rail shows it on
// this frame rather than on the next poll.
func (m *Model) showPin(group string, pin bool) {
	if m.pinnedGroups == nil {
		m.pinnedGroups = map[string]bool{}
	}
	if pin {
		m.pinnedGroups[group] = true
	} else {
		delete(m.pinnedGroups, group)
	}
}

// focusGroupRow puts the cursor back on a group after the tree is rebuilt
// around it, so the row the card was about stays the selected one.
func (m *Model) focusGroupRow(group string) {
	for i, row := range m.rows {
		if row.isGroup && row.group == group {
			m.cursor = i
			return
		}
	}
}
