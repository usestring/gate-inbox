package mcpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/parentseal"
	"github.com/usestring/gate-inbox/internal/pigate"
)

// The Pi gate's hook posts its blocks to the shared server, which takes them
// only from a proven session, as it does pi's auto mode.
func TestSharedServerTakesPiGateBlocksFromAProvenSession(t *testing.T) {
	dir, url := sharedTestServer(t)
	token, err := parentseal.CallerToken(dir, "abcd1234")
	if err != nil {
		t.Fatal(err)
	}
	block := `{"tool":"Bash","input":{"command":"rm -rf build"},"cwd":"/Users/example/project","decision":"deny","layer":"danger list","reason":"a deletion"}`
	for name, tc := range map[string]struct {
		id, token string
		want      int
	}{
		"a proven session": {"abcd1234", token, http.StatusNoContent},
		"no caller":        {"", "", http.StatusUnauthorized},
		"a made-up token":  {"abcd1234", "not-a-real-token", http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, url+pigate.BlocksPath, strings.NewReader(block))
			if err != nil {
				t.Fatal(err)
			}
			if tc.id != "" {
				req.Header.Set(CallerHeader, tc.id)
				req.Header.Set(CallerTokenHeader, tc.token)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}
