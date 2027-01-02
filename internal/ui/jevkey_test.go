package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/classifier"
	"github.com/usestring/gate-inbox/internal/store"
)

const testJevKey = "fake-jev-key-for-tests-WXYZ"

func openJevSettings(t *testing.T, m *Model) {
	t.Helper()
	m.openSettings()
	m.settings.field = settingsFieldJev
	m.handleSettingsKey(key("enter"))
	if !m.settings.jevPanel {
		t.Fatal("the JEV row did not open the JEV card")
	}
}

func pasteJevKey(t *testing.T, m *Model, value string) {
	t.Helper()
	m.settings.jevCursor = 1
	m.handleSettingsKey(key("enter"))
	if !m.settings.jevPasting {
		t.Fatal("enter on API key did not open the key input")
	}
	m.Update(tea.PasteMsg{Content: value})
	m.handleSettingsKey(key("enter"))
}

func TestJevKeyComesFromEnvFirst(t *testing.T) {
	t.Setenv(jevKeyEnv, "")
	m := buildModel(t)
	if key, source := m.jevKey(); key != "" || source != jevKeyNone {
		t.Fatalf("no env and no saved key gave %q from %v", key, source)
	}
	if access, ok := m.jevAccess(); ok || !strings.Contains(access, "no access") {
		t.Fatalf("access without a key = %q, %v", access, ok)
	}
	m.jevSavedKey = "fake-saved-jev-key"
	t.Setenv(jevKeyEnv, testJevKey)
	if key, source := m.jevKey(); key != testJevKey || source != jevKeyFromEnv {
		t.Fatalf("env key lost to %q from %v", key, source)
	}
	m.openSettings()
	m.settings.piAutoMode = true
	if summary := m.jevSettingsSummary(); summary != "suggest off · pi auto mode on · key from "+jevKeyEnv {
		t.Fatalf("summary = %q", summary)
	}
	t.Setenv(jevKeyEnv, "")
	if key, source := m.jevKey(); key != "fake-saved-jev-key" || source != jevKeySaved {
		t.Fatalf("saved key not used without env: %q from %v", key, source)
	}
}

func TestJevKeyPastePersistsMaskedAndPrivate(t *testing.T) {
	t.Setenv(jevKeyEnv, "")
	m := buildModel(t)
	openJevSettings(t, m)
	pasteJevKey(t, m, "  "+testJevKey+"\n")
	if m.settings.jevPasting || m.jevSavedKey != testJevKey {
		t.Fatalf("pasted key not saved: pasting=%v key=%q", m.settings.jevPasting, m.jevSavedKey)
	}
	path := jevKeyPath(m.configDir())
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("saved key file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v, want 0600", info.Mode().Perm())
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil || dir.Mode().Perm() != 0o700 {
		t.Fatalf("key dir mode %v (%v), want 0700", dir.Mode().Perm(), err)
	}
	if stored, err := readJevKey(m.configDir()); err != nil || stored != testJevKey {
		t.Fatalf("read back %q, %v", stored, err)
	}
	card := ansi.Strip(m.viewSettings())
	if strings.Contains(card, testJevKey) || !strings.Contains(card, "••••WXYZ") || !strings.Contains(card, "access: saved key") {
		t.Fatalf("card leaks or misreports the key:\n%s", card)
	}

	restarted := buildModel(t)
	restarted.hooks = m.hooks
	restarted.loadJevKey()
	if restarted.jevAPIKey() != testJevKey {
		t.Fatalf("saved key not loaded on restart: %q", restarted.jevAPIKey())
	}

	m.handleSettingsKey(key("x"))
	if m.jevSavedKey != "" {
		t.Fatal("x did not remove the saved key")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("key file survived removal: %v", err)
	}
}

func TestJevKeyInputMasksWhileTyping(t *testing.T) {
	t.Setenv(jevKeyEnv, "")
	m := buildModel(t)
	openJevSettings(t, m)
	m.settings.jevCursor = 1
	m.handleSettingsKey(key("enter"))
	m.Update(tea.PasteMsg{Content: testJevKey})
	if card := ansi.Strip(m.viewSettings()); strings.Contains(card, testJevKey) {
		t.Fatalf("key shown in clear while pasting:\n%s", card)
	}
	m.handleSettingsKey(key("esc"))
	if m.settings.jevPasting || m.jevSavedKey != "" {
		t.Fatal("esc saved the key")
	}
	if _, err := os.Stat(jevKeyPath(m.configDir())); !os.IsNotExist(err) {
		t.Fatalf("esc wrote a key file: %v", err)
	}
}

func TestMaskJevKey(t *testing.T) {
	for key, want := range map[string]string{
		"short-key":  "••••",
		testJevKey:   "••••WXYZ",
		"":           "••••",
		"abcdefghij": "••••",
	} {
		if got := maskJevKey(key); got != want {
			t.Fatalf("maskJevKey(%q) = %q want %q", key, got, want)
		}
	}
}

func TestJevCardToggleSharesTheExperiment(t *testing.T) {
	m := buildModel(t)
	openJevSettings(t, m)
	m.handleSettingsKey(key("right"))
	m.handleSettingsKey(key("esc"))
	m.handleSettingsKey(key("esc"))
	if !m.jevAutoSuggest || !storedJevAutoSuggest(m.store) {
		t.Fatal("JEV card toggle did not persist JEV Auto Suggest")
	}
	m.openSettings()
	m.settings.field = settingsFieldExperimental
	m.handleSettingsKey(key("enter"))
	if card := ansi.Strip(m.viewSettings()); !strings.Contains(card, "> Auto Suggest  ◂ on ▸") {
		t.Fatalf("Experimental card disagrees with the JEV card:\n%s", card)
	}
}

func TestEveryExperimentTogglesAndPersists(t *testing.T) {
	m := buildModel(t)
	for i, feature := range experiments {
		onByDefault := feature.setting == waitForRepliesSetting || feature.setting == readyAgentSetting || store.SwitchDefault(feature.setting)
		if got := storedExperiment(m.store, feature.setting); got != onByDefault {
			t.Fatalf("%s default = %v, want %v", feature.name, got, onByDefault)
		}
		m.openSettings()
		m.settings.field = settingsFieldExperimental
		m.handleSettingsKey(key("enter"))
		for range i {
			m.handleSettingsKey(key("down"))
		}
		if m.settings.experimentalCursor != i {
			t.Fatalf("cursor %d, want %d", m.settings.experimentalCursor, i)
		}
		m.handleSettingsKey(key("enter"))
		m.handleSettingsKey(key("esc"))
		m.handleSettingsKey(key("esc"))
		if got := storedExperiment(m.store, feature.setting); got == onByDefault {
			t.Fatalf("%s stayed %v after toggling", feature.name, got)
		}
	}
	m.openSettings()
	m.settings.field = settingsFieldExperimental
	m.handleSettingsKey(key("enter"))
	m.handleSettingsKey(key("up"))
	if m.settings.experimentalCursor != len(experiments)-1 {
		t.Fatalf("up from the first experiment landed on %d", m.settings.experimentalCursor)
	}
	setting := experiments[len(experiments)-1].setting
	before := storedExperiment(m.store, setting)
	m.handleSettingsKey(key("enter"))
	m.handleSettingsKey(key("esc"))
	m.handleSettingsKey(key("esc"))
	if storedExperiment(m.store, setting) == before {
		t.Fatal("toggling the last experiment did not persist")
	}
}

func TestJevFeaturesStayOffWithASavedKeyUntilEnabled(t *testing.T) {
	t.Setenv(jevKeyEnv, "")
	m := newSessionJevModel(t)
	m.jevSavedKey = testJevKey
	if cmd := m.schedulePromptJev(); cmd != nil {
		t.Fatal("a saved key alone queued a JEV request with the experiment off")
	}
	m.jevAutoSuggest = true
	if cmd := m.schedulePromptJev(); cmd == nil {
		t.Fatal("a saved key with JEV on did not queue a request")
	}
	m.jevSavedKey = ""
	if cmd := m.schedulePromptJev(); cmd != nil {
		t.Fatal("no key at all still queued a request")
	}
}

func TestArchiveChordPreservesJevKeyInput(t *testing.T) {
	m := buildModel(t)
	openJevSettings(t, m)
	m.settings.jevCursor = 1
	m.handleSettingsKey(key("enter"))
	m.settings.jevInput.SetValue(testJevKey)

	m.handleKey(ctrlX())

	if m.mode != modeSettings || !m.settings.jevPanel || !m.settings.jevPasting {
		t.Fatal("kill chord closed the API key editor")
	}
	if m.settings.jevInput.Value() != testJevKey {
		t.Fatal("kill chord changed the entered API key")
	}
}

func TestClassifierSwitchKeepsKeysPrivateAndSeparate(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv("WORKERS_API_KEY", "")
	t.Setenv("WORKERS_AI_URL", "https://worker.example")
	m := buildModel(t)
	openJevSettings(t, m)
	pasteJevKey(t, m, testJevKey)
	m.settings.jevCursor = 2
	m.handleSettingsKey(key("right"))
	if m.classifierProvider() != classifier.Clef || m.jevAPIKey() != "" {
		t.Fatal("Clef reused the JEV key")
	}
	value, err := m.store.Setting(classifier.ProviderSetting)
	if err != nil || classifier.Parse(value) != classifier.Clef {
		t.Fatalf("selection not persisted: %q, %v", value, err)
	}
	clefKey := "fixture-clef-secret-ABCD"
	pasteJevKey(t, m, clefKey)
	if m.jevAPIKey() != clefKey {
		t.Fatal("Clef did not use its own saved key")
	}
	card := ansi.Strip(m.viewSettings())
	if strings.Contains(card, clefKey) || strings.Contains(card, testJevKey) {
		t.Fatal("settings exposed a full credential")
	}
	info, err := os.Stat(classifier.Clef.KeyPath(m.configDir()))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("Clef key permissions: %v %v", info, err)
	}
	m.handleSettingsKey(key("x"))
	if m.clefSavedKey != "" {
		t.Fatal("Clef key not removed")
	}
	if got, err := classifier.JEV.ReadSavedKey(m.configDir()); err != nil || got != testJevKey {
		t.Fatalf("removing Clef changed JEV: %q %v", got, err)
	}
	m.settings.jevCursor = 2
	m.handleSettingsKey(key("left"))
	if m.jevAPIKey() != testJevKey {
		t.Fatal("switching back lost JEV access")
	}
}

func TestClassifierSwitchDiscardsPreviousProviderResults(t *testing.T) {
	m := buildModel(t)
	openJevSettings(t, m)
	m.quick.suggestions = []string{"old provider pick"}
	m.promptJev = promptJevState{seq: 1, choice: "old"}
	m.jevCopy = jevCopyState{generation: 1, picks: []string{"old"}}
	m.jevCopyOn = true
	m.jevFinishCheck = true
	m.settings.jevCursor = 2
	m.handleSettingsKey(key("right"))
	m.applyJevCopy(jevCopyResultMsg{generation: 1, ok: true, texts: []string{"stale"}})
	m.applyPromptJev(promptJevResultMsg{seq: 1, choice: "stale"})
	m.applyJevFinish(jevFinishResultMsg{generation: 0, ok: true, id: "old", digest: "stale"})
	if len(m.quick.suggestions) != 0 || m.promptJev.choice != "" || len(m.jevCopy.picks) != 0 || len(m.jevFinish.asked) != 0 {
		t.Fatal("previous provider result survived the switch")
	}
}

// People look for this row as JEV or as pi's permission switch, so its
// label and summary carry those words for search to match.
func TestSettingsSearchFindsTheJevCard(t *testing.T) {
	m := buildModel(t)
	m.openSettings()
	for _, query := range []string{"jev", "permission", "pi auto mode", "Auto Mode"} {
		m.settings.search.SetValue(query)
		if !slices.Contains(m.matchingSettings(), settingsFieldJev) {
			t.Errorf("searching %q missed the JEV card", query)
		}
	}
}

// The Pi permissions row skips permissions for every pi session; it is saved
// to the store the pi hook reads on each call.
func TestPiPermissionsRowSkipsPermissionsForEveryPiSession(t *testing.T) {
	m := buildModel(t)
	openJevSettings(t, m)
	if m.settings.piSkipPermissions || !strings.Contains(ansi.Strip(m.viewJevSettings()), "Pi permissions") {
		t.Fatalf("Pi permissions row missing or on by default: %v", m.settings.piSkipPermissions)
	}
	m.settings.jevCursor = jevRowPiSkipPermissions
	m.handleSettingsKey(key("right"))
	if !m.settings.piSkipPermissions || !strings.Contains(ansi.Strip(m.viewJevSettings()), "skipped") {
		t.Fatal("←→ on the Pi permissions row did not skip pi permissions")
	}
	if !strings.Contains(m.jevSettingsSummary(), "pi permissions skipped") {
		t.Fatalf("summary = %q, want it to say pi permissions are skipped", m.jevSettingsSummary())
	}
	m.persistSettings()
	if !m.store.PiSkipPermissions() {
		t.Fatal("the store does not hold pi permissions skipped")
	}
}
