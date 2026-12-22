package trackusage

import (
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	good := map[string]string{
		"":                      "",
		"   ":                   "",
		"raf-every-6h":          "raf-every-6h",
		"  Review-PR  ":         "review-pr",
		"goal-x.y_z":            "goal-x.y_z",
		"0":                     "0",
		strings.Repeat("a", 32): strings.Repeat("a", 32),
	}
	for in, want := range good {
		if got, err := Normalize(in); err != nil || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		strings.Repeat("a", 33), "-lead", ".lead", "_lead", "has space", "slash/es", "colon:x",
		"gh-x", "GH-y", "name@host", "name%40host",
		"other", "UNSET", " invalid ", "ünicode",
	}
	for _, in := range bad {
		if got, err := Normalize(in); err == nil {
			t.Errorf("Normalize(%q) = %q, want an error", in, got)
		}
	}
}

func TestNormalizeRun(t *testing.T) {
	const id = "6F9619FF-8B86-D011-B42D-00C04FC964FF"
	if got, err := NormalizeRun(id); err != nil || got != strings.ToLower(id) {
		t.Fatalf("NormalizeRun(uuid) = %q, %v", got, err)
	}
	if got, err := NormalizeRun("abcd1234"); err != nil || got != "abcd1234" {
		t.Fatalf("NormalizeRun(board id) = %q, %v", got, err)
	}
	if _, err := Normalize(id); err == nil {
		t.Fatal("a workload name took a UUID, which only a run id may be")
	}
	if _, err := NormalizeRun("gh-x"); err == nil {
		t.Fatal("a run id took a gh- prefix")
	}
}

func TestMessagesNameTheRule(t *testing.T) {
	_, err := Normalize("bad name")
	if err == nil || !strings.Contains(err.Error(), Rule) {
		t.Fatalf("error %v does not state the rule", err)
	}
}

func TestEachRefusalNamesItsReason(t *testing.T) {
	long := strings.Repeat("a", 33)
	for _, tc := range []struct {
		run  bool
		in   string
		want string
	}{
		{false, long, `workload name "` + long + `" is 33 chars; CLI Proxy workload names are at most 32 ([a-z0-9][a-z0-9._-]{0,31})`},
		{false, " " + strings.ToUpper(long) + " ", `workload name "` + long + `" is 33 chars`},
		{true, long, `run id "` + long + `" is 33 chars; CLI Proxy run ids are at most 32 ([a-z0-9][a-z0-9._-]{0,31})`},
		{false, "gh-x", "starts with gh-"},
		{false, "unset", "is reserved"},
		{false, "name@host", "looks like an email address"},
		// Too long and a refused character: the length is not the only reason.
		{false, long + " b", "does not fit the rule"},
	} {
		norm := Normalize
		if tc.run {
			norm = NormalizeRun
		}
		_, err := norm(tc.in)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("normalize(%q, run=%v) = %v, want it to say %q", tc.in, tc.run, err, tc.want)
		}
	}
}
