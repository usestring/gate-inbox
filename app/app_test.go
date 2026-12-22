// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package app

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/mcpserver"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

func TestPrintHelpDoesNotRequireATerminal(t *testing.T) {
	var out bytes.Buffer
	if err := printHelp(&out, nil); err != nil {
		t.Fatalf("printHelp: %v", err)
	}
	for _, want := range []string{
		"Usage: gate-inbox [command]",
		"Run the interactive manager when no command is given.",
		"demo reviews",
		"pi-proposals try",
		"-h, --help",
		"-v, --version",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("help text does not contain %q:\n%s", want, out.String())
		}
	}
}

type failingHelpWriter struct{}

func (failingHelpWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestPrintHelpReturnsWriteError(t *testing.T) {
	if err := printHelp(failingHelpWriter{}, nil); err == nil {
		t.Fatal("printHelp succeeded after the writer failed")
	}
}

// Startup is the only place the alternate-scroll reset goes out, and it
// cannot be exercised headlessly: runBoard() takes over the terminal. Reading
// the call out of the syntax tree still fails if it is dropped, which is
// what would put wheel notches back on the session cursor (#110).
func TestStartupDisablesAlternateScroll(t *testing.T) {
	run := runFunc(t)
	found := false
	ast.Inspect(run, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "DisableAlternateScroll" {
			return true
		}
		if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "ui" {
			found = true
		}
		return true
	})
	if !found {
		t.Fatal("runBoard() never calls ui.DisableAlternateScroll")
	}
}

func TestResolveVersion(t *testing.T) {
	cases := []struct {
		label         string
		embedded      string
		moduleVersion string
		hasInfo       bool
		want          string
	}{
		{"ldflags win", "0.11.0", "v0.11.0", true, "0.11.0"},
		{"ldflags win over missing info", "0.11.0", "", false, "0.11.0"},
		{"go install at a tag", devVersion, "v0.11.0", true, "0.11.0"},
		{"pseudo-version", devVersion, "v0.10.6-0.20260730153639-3b5b8a9a5649", true, devVersion},
		{"go run", devVersion, "(devel)", true, devVersion},
		{"empty module version", devVersion, "", true, devVersion},
		{"no build info", devVersion, "", false, devVersion},
		{"two components", devVersion, "v0.11", true, devVersion},
		{"non-numeric", devVersion, "vX.Y.Z", true, devVersion},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			var info *debug.BuildInfo
			if tc.hasInfo {
				info = &debug.BuildInfo{Main: debug.Module{Version: tc.moduleVersion}}
			}
			if got := resolveVersion(tc.embedded, info, tc.hasInfo); got != tc.want {
				t.Fatalf("resolveVersion(%q, %q) = %q, want %q", tc.embedded, tc.moduleVersion, got, tc.want)
			}
		})
	}
}

// The commit lookup keys on this module's path, which it reads off a type
// rather than spelling out; a wrong derivation would find no commit anywhere.
func TestOwnModulePathIsTheModule(t *testing.T) {
	if ownModulePath != modulePath {
		t.Fatalf("ownModulePath = %q, want %q", ownModulePath, modulePath)
	}
}

func TestResolveCommit(t *testing.T) {
	const (
		revision = "5961a7cfbdd560d93ecf56d999743ff08404203a"
		pinned   = "v1.7.1-0.20261205041950-1fc6291b0a6a"
	)
	vcs := func(revision, modified string) []debug.BuildSetting {
		settings := []debug.BuildSetting{{Key: "vcs", Value: "git"}}
		if revision != "" {
			settings = append(settings, debug.BuildSetting{Key: "vcs.revision", Value: revision})
		}
		if modified != "" {
			settings = append(settings, debug.BuildSetting{Key: "vcs.modified", Value: modified})
		}
		return settings
	}
	// own is this module's own main; linked is another module's main with
	// this module as a dependency pinned at version, as the company build is.
	own := func(version string, settings []debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: version}, Settings: settings}
	}
	linked := func(dep *debug.Module, settings []debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{
			Main:     debug.Module{Path: "example.com/company/gate-inbox", Version: "(devel)"},
			Deps:     []*debug.Module{{Path: "example.com/other", Version: "v1.0.0"}, dep},
			Settings: settings,
		}
	}
	cases := []struct {
		label    string
		embedded string
		info     *debug.BuildInfo
		want     string
	}{
		{"ldflags win, shortened", revision, own("(devel)", vcs("0000000000000000000000000000000000000000", "true")), "5961a7cf"},
		{"ldflags win over missing info", "5961a7cf", nil, "5961a7cf"},
		{"go build in a clean checkout", "", own("v0.0.0-20261205082606-5961a7cfbdd5", vcs(revision, "false")), "5961a7cf"},
		{"go build in a dirty checkout", "", own("v0.0.0-20261205082606-5961a7cfbdd5+dirty", vcs(revision, "true")), "5961a7cf-dirty"},
		{"go install at a commit", "", own("v1.7.1-0.20261205082606-5961a7cfbdd5", nil), "5961a7cf"},
		{"go install at a tag", "", own("v1.7.0", nil), ""},
		{"go run", "", own("(devel)", nil), ""},
		{"dependency pinned at a commit", "", linked(&debug.Module{Path: modulePath, Version: pinned}, nil), "1fc6291b"},
		// The main module's stamp names the other repository's commit.
		{"dependency ignores the main module's stamp", "", linked(&debug.Module{Path: modulePath, Version: pinned}, vcs(revision, "true")), "1fc6291b"},
		{"dependency pinned at a tag", "", linked(&debug.Module{Path: modulePath, Version: "v1.7.0"}, vcs(revision, "false")), ""},
		{"dependency replaced by a fork at a commit", "", linked(&debug.Module{Path: modulePath, Version: "v1.7.0",
			Replace: &debug.Module{Path: "example.com/fork/gate-inbox", Version: "v0.0.0-20261201000000-abcdef012345"}}, nil), "abcdef01"},
		{"dependency replaced by a local directory", "", linked(&debug.Module{Path: modulePath, Version: "v1.7.0",
			Replace: &debug.Module{Path: "../gate-inbox"}}, nil), ""},
		{"incompatible pseudo-version", "", linked(&debug.Module{Path: modulePath, Version: "v2.0.1-0.20261205041950-1fc6291b0a6a+incompatible"}, nil), "1fc6291b"},
		{"pre-release pseudo-version", "", linked(&debug.Module{Path: modulePath, Version: "v1.8.0-rc.1.0.20261205041950-1fc6291b0a6a"}, nil), "1fc6291b"},
		{"pre-release tag", "", linked(&debug.Module{Path: modulePath, Version: "v1.8.0-rc.1"}, nil), ""},
		{"not linked at all", "", linked(&debug.Module{Path: "example.com/unrelated", Version: pinned}, nil), ""},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			if got := resolveCommit(tc.embedded, tc.info, tc.info != nil); got != tc.want {
				t.Fatalf("resolveCommit(%q) = %q, want %q", tc.embedded, got, tc.want)
			}
		})
	}
}

// Somebody reporting a bug has to be able to find the log without being
// told where a config directory lives.
func TestPrintLogPathNamesTheFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.HomeEnv, home)
	t.Setenv(logging.LevelEnv, "")
	t.Setenv(logging.FileEnv, "")

	var out bytes.Buffer
	if err := printLogPath(&out); err != nil {
		t.Fatalf("printLogPath: %v", err)
	}
	want := filepath.Join(home, logging.DirName, logging.FileName)
	if !strings.Contains(out.String(), want) {
		t.Fatalf("printLogPath did not name %s:\n%s", want, out.String())
	}
	for _, field := range []string{"log level:", "rotation:"} {
		if !strings.Contains(out.String(), field) {
			t.Fatalf("printLogPath is missing %q:\n%s", field, out.String())
		}
	}
}

// The environment override is what a user turns on for one run, so it has
// to beat whatever the config says.
func TestPrintLogPathHonoursTheEnvironment(t *testing.T) {
	home := t.TempDir()
	elsewhere := filepath.Join(t.TempDir(), "chasing-a-bug.log")
	t.Setenv(config.HomeEnv, home)
	t.Setenv(logging.LevelEnv, "trace")
	t.Setenv(logging.FileEnv, elsewhere)

	var out bytes.Buffer
	if err := printLogPath(&out); err != nil {
		t.Fatalf("printLogPath: %v", err)
	}
	if !strings.Contains(out.String(), elsewhere) {
		t.Fatalf("printLogPath ignored %s:\n%s", logging.FileEnv, out.String())
	}
	if !strings.Contains(out.String(), "trace") {
		t.Fatalf("printLogPath ignored %s:\n%s", logging.LevelEnv, out.String())
	}
}

// runFunc is board.go's runBoard(), the one seam the manager's exit hangs off.
func runFunc(t *testing.T) *ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "board.go", nil, 0)
	if err != nil {
		t.Fatalf("parse board.go: %v", err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "runBoard" && fn.Recv == nil {
			return fn
		}
	}
	t.Fatal("board.go has no runBoard function")
	return nil
}

// deferredCallNames is every function a body defers, by the name at the end
// of the call: "driver.RestorePinnedWindows()" and "restoreOnHangup(driver)()"
// both answer for the call that carries the name.
func deferredCallNames(fn *ast.FuncDecl) []string {
	var names []string
	ast.Inspect(fn, func(node ast.Node) bool {
		stmt, ok := node.(*ast.DeferStmt)
		if !ok {
			return true
		}
		ast.Inspect(stmt.Call, func(inner ast.Node) bool {
			switch expr := inner.(type) {
			case *ast.SelectorExpr:
				names = append(names, expr.Sel.Name)
			case *ast.Ident:
				names = append(names, expr.Name)
			}
			return true
		})
		return true
	})
	return names
}

// The preview pins a session's tmux window to the panel's size, and on a
// shared server that window is the operator's own. Nothing but the manager's
// exit puts it back: a window left manual stays frozen at the size of a panel
// that is gone, and resizing the terminal never moves it again. runBoard() takes
// over the terminal and cannot be exercised headlessly, so the wiring is read
// out of the syntax tree the way the alternate-scroll reset above is.
func TestExitRestoresPinnedWindows(t *testing.T) {
	deferred := deferredCallNames(runFunc(t))
	for _, want := range []string{"RestorePinnedWindows", "restoreOnHangup"} {
		if !slices.Contains(deferred, want) {
			t.Fatalf("runBoard() never defers %s; it defers %v", want, deferred)
		}
	}
}

func TestUnknownCommandNamesTheVerbAndTheHelp(t *testing.T) {
	err := unknownCommand("session")
	if err == nil {
		t.Fatal("an unknown verb must be refused")
	}
	for _, want := range []string{`"session"`, "gate-inbox help"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q should mention %s", err, want)
		}
	}
	// A mistyped verb exits 2, as it did before the app package existed.
	if code := ExitCode(err); code != 2 {
		t.Fatalf("exit code %d, want 2", code)
	}
}

// A delegating MCP server passes this code's error on unchanged rather than
// answering again in process, so it must not be the code a usage error gets.
func TestAnswerRefusalHasADistinctExitCode(t *testing.T) {
	refused := &sessioncmd.AnswerRefused{Err: errors.New("refused")}
	if code := ExitCode(refused); code != sessioncmd.AnswerRefusedExitCode {
		t.Fatalf("answer refusal exit code = %d, want %d", code, sessioncmd.AnswerRefusedExitCode)
	}
	if code := ExitCode(errors.New("flag provided but not defined: -keys-json")); code == sessioncmd.AnswerRefusedExitCode {
		t.Fatal("a plain error exits with the answer-refusal code")
	}
}

func TestLaunchApprovalHasADistinctExitCode(t *testing.T) {
	if code := ExitCode(&sessioncmd.LaunchApprovalNeeded{}); code != sessioncmd.LaunchApprovalExitCode {
		t.Fatalf("exit code = %d, want %d", code, sessioncmd.LaunchApprovalExitCode)
	}
}

// A generated opencode config starts the server with the steering flag; a
// bare `mcp`, which every other launch runs, carries none, and a style the
// build has no steering for fails the start instead of serving without it.
func TestMCPSteeringFlag(t *testing.T) {
	cases := []struct {
		args    []string
		want    string
		wantErr bool
	}{
		{nil, "", false},
		{[]string{"--steering", "opencode"}, "opencode", false},
		{[]string{"--steering=opencode"}, "opencode", false},
		{[]string{"--steering", "claude"}, "", true},
		{[]string{"--nope"}, "", true},
	}
	for _, c := range cases {
		got, _, err := mcpSteering(c.args)
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("mcpSteering(%q) = %q, %v; want %q, error %v", c.args, got, err, c.want, c.wantErr)
		}
	}
}

// A server started without --profile serves every tool, as every
// registration written before profiles expects; a profile it does not know
// fails the start.
func TestMCPProfileFlag(t *testing.T) {
	cases := []struct {
		args    []string
		want    mcpserver.Profile
		wantErr bool
	}{
		{nil, mcpserver.ProfileAll, false},
		{[]string{"--profile", "core"}, mcpserver.ProfileCore, false},
		{[]string{"--profile=admin"}, mcpserver.ProfileAdmin, false},
		{[]string{"--steering", "opencode", "--profile", "core"}, mcpserver.ProfileCore, false},
		{[]string{"--profile", "everything"}, "", true},
	}
	for _, c := range cases {
		_, got, err := mcpSteering(c.args)
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("mcpSteering(%q) profile = %q, %v; want %q, error %v", c.args, got, err, c.want, c.wantErr)
		}
	}
}
