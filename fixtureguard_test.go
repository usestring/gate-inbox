package main

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// A shell fixture that loops forever, or sleeps for ten minutes or more,
// outlives the test that started it whenever that test dies before its
// t.Cleanup: a `go test -timeout` panic, or Claude Code stopping an idle
// session's background shells under memory pressure. Seven program-PID
// fixtures, hours old, were found looping on a Mac that was already short of
// CPU (#1017). The fix there was a fixture that watches the process it was
// started from and leaves when it goes; this keeps every other fixture to the
// same rule.
//
// A fixture passes when its own text bounds it: a parent check ($PPID,
// kill -0, perl's kill 0, getppid) or a timeout. One bounded by something outside its text,
// or text that is never run at all, says so with a "fixtureguard:" comment on
// its line or the line above, giving the reason.
func TestShellFixturesCannotOutliveAKilledTestRun(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var found []fixtureFinding
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		switch {
		case rel == "fixtureguard_test.go":
			// Its own cases are the patterns it looks for.
		case strings.HasSuffix(rel, "_test.go"):
			found = append(found, goFixtureFindings(t, path, rel)...)
		case filepath.Dir(rel) == "scripts" && strings.HasSuffix(rel, ".sh"):
			found = append(found, shellFixtureFindings(t, path, rel)...)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Errorf("%s:%d: fixture runs unbounded (%s) with no parent check or timeout; "+
			"watch the parent as internal/adopt/programpid_test.go does, or say why it is bounded in a fixtureguard: comment",
			f.file, f.line, f.why)
	}
}

// The guard has to catch the fixture #1017 fixed, as it was, and pass it as
// it is now.
func TestFixtureGuardCatchesTheProgramPIDFixtureBeforeItsFix(t *testing.T) {
	before := "#!/bin/sh\necho $$ > 'pid'\nwhile :; do sleep 1; done\n"
	after := "#!/bin/sh\necho $$ > 'pid'\nparent=$PPID\nwhile kill -0 \"$parent\" 2>/dev/null; do sleep 1; done\n"
	if why := unboundedFixture(before); why == "" {
		t.Error("passed the pre-#1017 program-PID fixture, which leaked when go test was killed")
	}
	if why := unboundedFixture(after); why != "" {
		t.Errorf("flagged the fixed program-PID fixture: %s", why)
	}
	for _, text := range []string{
		"while true; do date; done",
		"exec sleep 3600",
		"sleep 600",
		"sleep 1h",
		"sh -c 'sleep infinity'",
	} {
		if unboundedFixture(text) == "" {
			t.Errorf("passed %q", text)
		}
	}
	for _, text := range []string{
		"sleep 599",
		"sleep 9m",
		"timeout 300 sh -c 'while :; do :; done'",
		"while [ $i -le 600 ]; do i=$((i+1)); done",
		"sleep 0.05",
	} {
		if why := unboundedFixture(text); why != "" {
			t.Errorf("flagged %q: %s", text, why)
		}
	}

	src := "package x\nfunc f() {\n\tscript := \"#!/bin/sh\\n\" +\n\t\t\"while :; do sleep 1; done\\n\"\n\t_ = script\n}\n"
	file := filepath.Join(t.TempDir(), "x_test.go")
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := goFixtureFindings(t, file, "x_test.go"); len(got) != 1 || got[0].line != 3 {
		t.Errorf("a fixture split over a + chain: got %+v, want one finding at line 3", got)
	}
}

type fixtureFinding struct {
	file string
	line int
	why  string
}

var (
	unboundedLoop = regexp.MustCompile(`\bwhile\s+(:|true)\s*(;|\n|$|do\b)|\buntil\s+false\b`)
	longSleep     = regexp.MustCompile(`\bsleep\s+(infinity|[0-9]+(?:\.[0-9]+)?)([smhd]?)\b`)
	fixtureBound  = regexp.MustCompile(`\$PPID|\bkill\s+-0\b|\bkill\s*\(?\s*0\s*,|\bgetppid\b|\btimeout\s+(?:-\S+\s+)*[0-9]`)
)

// longSleepSeconds is the shortest sleep the guard calls unbounded.
const longSleepSeconds = 600

// unboundedFixture says what makes text an unbounded fixture, or "" when it
// is not one or bounds itself.
func unboundedFixture(text string) string {
	if fixtureBound.MatchString(text) {
		return ""
	}
	if m := unboundedLoop.FindString(text); m != "" {
		return strings.TrimSpace(m)
	}
	for _, m := range longSleep.FindAllStringSubmatch(text, -1) {
		if m[1] == "infinity" {
			return m[0]
		}
		n, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		switch m[2] {
		case "m":
			n *= 60
		case "h":
			n *= 3600
		case "d":
			n *= 86400
		}
		if n >= longSleepSeconds {
			return m[0]
		}
	}
	return ""
}

// goFixtureFindings reads a test file's string literals as the fixtures they
// may be. A + chain of literals is read as one text, so a parent check on one
// line of a script built up over several still counts. Literals side by side
// in a call or a list ("sleep", "600") are read as the command they spell.
func goFixtureFindings(t *testing.T, path, rel string) []fixtureFinding {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	annotated := map[int]bool{}
	for _, group := range file.Comments {
		for _, c := range group.List {
			if strings.Contains(c.Text, "fixtureguard:") {
				annotated[fset.Position(c.Slash).Line] = true
			}
		}
	}
	var found []fixtureFinding
	report := func(pos token.Pos, text string) {
		why := unboundedFixture(text)
		if why == "" {
			return
		}
		line := fset.Position(pos).Line
		if annotated[line] || annotated[line-1] {
			return
		}
		found = append(found, fixtureFinding{file: rel, line: line, why: why})
	}
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				if n.Op != token.ADD {
					return true
				}
				var text strings.Builder
				for _, lit := range chainLiterals(n) {
					text.WriteString(literalText(lit))
					text.WriteByte(' ')
				}
				report(n.Pos(), text.String())
				// Calls inside the chain still get their own look.
				for _, side := range []ast.Expr{n.X, n.Y} {
					if _, ok := side.(*ast.BasicLit); !ok {
						if _, ok := side.(*ast.BinaryExpr); !ok {
							walk(side)
						}
					}
				}
				return false
			case *ast.BasicLit:
				report(n.Pos(), literalText(n))
			case *ast.CallExpr:
				reportAdjacent(n.Args, report)
			case *ast.CompositeLit:
				reportAdjacent(n.Elts, report)
			}
			return true
		})
	}
	walk(file)
	return found
}

// reportAdjacent reads a literal "sleep" followed by a literal number as one
// command, since that is how exec.Command and tmux's argv receive it.
func reportAdjacent(exprs []ast.Expr, report func(token.Pos, string)) {
	for i := 0; i+1 < len(exprs); i++ {
		a, okA := exprs[i].(*ast.BasicLit)
		b, okB := exprs[i+1].(*ast.BasicLit)
		if okA && okB && literalText(a) == "sleep" {
			report(a.Pos(), "sleep "+literalText(b))
		}
	}
}

func chainLiterals(n *ast.BinaryExpr) []*ast.BasicLit {
	var lits []*ast.BasicLit
	for _, side := range []ast.Expr{n.X, n.Y} {
		switch side := side.(type) {
		case *ast.BasicLit:
			lits = append(lits, side)
		case *ast.BinaryExpr:
			if side.Op == token.ADD {
				lits = append(lits, chainLiterals(side)...)
			}
		}
	}
	return lits
}

func literalText(lit *ast.BasicLit) string {
	if lit.Kind != token.STRING {
		return lit.Value
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return lit.Value
	}
	return s
}

// shellFixtureFindings reads a script line by line: what it starts in the
// background or in a server of its own is not reached by its EXIT trap when
// the script is killed.
func shellFixtureFindings(t *testing.T, path, rel string) []fixtureFinding {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var found []fixtureFinding
	prev := ""
	scanner := bufio.NewScanner(f)
	for line := 1; scanner.Scan(); line++ {
		text := scanner.Text()
		trimmed := strings.TrimSpace(text)
		if !strings.HasPrefix(trimmed, "#") && !strings.Contains(prev, "fixtureguard:") {
			if why := unboundedFixture(text); why != "" && !strings.Contains(text, "fixtureguard:") {
				found = append(found, fixtureFinding{file: rel, line: line, why: why})
			}
		}
		prev = text
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}
