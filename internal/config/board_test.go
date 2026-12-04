package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The sidebar side is read from [board], defaults to the right when the
// file says nothing, and takes either spelling of case and padding.
func TestBoardSidebar(t *testing.T) {
	for _, tc := range []struct {
		name, file, want string
	}{
		{name: "absent file", file: "", want: SidebarRight},
		{name: "no board section", file: "poll_interval = \"2s\"\n", want: SidebarRight},
		{name: "empty value", file: "[board]\nsidebar = \"\"\n", want: SidebarRight},
		{name: "right", file: "[board]\nsidebar = \"right\"\n", want: SidebarRight},
		{name: "left", file: "[board]\nsidebar = \"left\"\n", want: SidebarLeft},
		{name: "loose spelling", file: "[board]\nsidebar = \" Left \"\n", want: SidebarLeft},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := loadFile(t, tc.file).Board.Sidebar; got != tc.want {
				t.Fatalf("board.sidebar = %q, want %q", got, tc.want)
			}
		})
	}
}

// A side the board cannot draw is refused at load, naming the key, rather
// than quietly drawn as the default.
func TestBoardSidebarRejectsUnknownSide(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[board]\nsidebar = \"top\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadDir(dir)
	if err == nil || !strings.Contains(err.Error(), "board.sidebar") {
		t.Fatalf("LoadDir err = %v, want one naming board.sidebar", err)
	}
}

// The written default documents the setting, commented out, and the
// built-in config resolves it to the right.
func TestDefaultConfigDocumentsSidebar(t *testing.T) {
	if !strings.Contains(defaultConfig, "# [board]\n# sidebar = \"right\"\n# offer_cli_on_limit = true\n") {
		t.Fatal("default config does not document [board] sidebar")
	}
	cfg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Board.Sidebar != SidebarRight {
		t.Fatalf("default board.sidebar = %q, want %q", cfg.Board.Sidebar, SidebarRight)
	}
}

// Offering another CLI on a usage limit is on by default and off only when
// [board] says false.
func TestBoardOfferCLIOnLimitDefaultsOn(t *testing.T) {
	if !loadFile(t, "").Board.OffersCLIOnLimit() {
		t.Fatal("offer_cli_on_limit is off with no config")
	}
	if !loadFile(t, "[board]\nsidebar = \"left\"\n").Board.OffersCLIOnLimit() {
		t.Fatal("offer_cli_on_limit is off when [board] does not set it")
	}
	if loadFile(t, "[board]\noffer_cli_on_limit = false\n").Board.OffersCLIOnLimit() {
		t.Fatal("offer_cli_on_limit = false was not read")
	}
}

// Coalescing queued messages is on by default and off only when
// [delivery] says false.
func TestDeliveryCoalesceDefaultsOn(t *testing.T) {
	if !loadFile(t, "").Delivery.Coalesces() {
		t.Fatal("coalesce is off with no config")
	}
	if loadFile(t, "[delivery]\ncoalesce = false\n").Delivery.Coalesces() {
		t.Fatal("coalesce = false was not read")
	}
}

// A child's background rest wakes its spawner by default and is quiet only
// when [children] opts in.
func TestChildrenQuietBackgroundRestIsOptIn(t *testing.T) {
	if loadFile(t, "").Children.QuietBackgroundRest {
		t.Fatal("quiet_background_rest is on with no config")
	}
	if !loadFile(t, "[children]\nquiet_background_rest = true\n").Children.QuietBackgroundRest {
		t.Fatal("quiet_background_rest = true was not read")
	}
	if !strings.Contains(defaultConfig, "\n# quiet_background_rest = false\n") {
		t.Fatal("the first-run file does not show quiet_background_rest off")
	}
}
