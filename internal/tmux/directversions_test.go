package tmux

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"testing"
)

// A version joins directVersions only with a CI job that runs the direct
// client's tests against it: CI's test job for the tmux its runner ships, and
// tmux-direct.yml for every other one.
func TestEveryDirectVersionIsTestedInCI(t *testing.T) {
	tested := map[string]bool{}
	ci := workflowMatches(t, "ci.yml", `(?m)^  TMUX_VERSION: "([^"]+)"$`)
	if len(ci) != 1 {
		t.Fatalf("ci.yml names %d TMUX_VERSIONs, want 1: %q", len(ci), ci)
	}
	tested[ci[0]] = true
	for _, version := range workflowMatches(t, "tmux-direct.yml", `(?m)^          - tmux: "([^"]+)"$`) {
		if tested[version] {
			t.Errorf("tmux %s is tested twice", version)
		}
		tested[version] = true
	}
	allowed := slices.Sorted(maps.Keys(directVersions))
	covered := slices.Sorted(maps.Keys(tested))
	if !slices.Equal(allowed, covered) {
		t.Fatalf("directVersions %q, but CI tests the direct client on %q", allowed, covered)
	}
}

func workflowMatches(t *testing.T, name, pattern string) []string {
	t.Helper()
	data, err := os.ReadFile("../../.github/workflows/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(string(data), -1) {
		found = append(found, m[1])
	}
	return found
}
