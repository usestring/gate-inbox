package mcpreg

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/trackusage"
)

// A session on a provider may take the board's warmed standby server,
// so its launch command says so; a session the standby cannot serve
// as-is (profile-restricted, skip-permissions plugin, tracked
// workload, or no provider at all) keeps the cold private start and
// its command says nothing about a standby.
func TestApplyOpencodeStandbyFlag(t *testing.T) {
	providerEnv := func() map[string]string {
		return map[string]string{hooks.EnvSessionID: "abcd1234", extension.ProviderNameEnv: "my-proxy"}
	}
	cases := []struct {
		name    string
		env     func() map[string]string
		profile string
		skip    bool
		want    bool
	}{
		{"provider session", providerEnv, "", false, true},
		{"skip permissions", providerEnv, "", true, false},
		{"tracked workload", func() map[string]string {
			env := providerEnv()
			env[trackusage.Env] = "nightly"
			return env
		}, "", false, false},
		{"profile restricted", providerEnv, "work", false, false},
		{"own login", func() map[string]string {
			return map[string]string{hooks.EnvSessionID: "abcd1234"}
		}, "", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			command, err := ApplyProfile("opencode", "/opt/bin/gate-inbox", t.TempDir(), "opencode", tc.env(), "my-proxy/glm-x", tc.profile, "", tc.skip, false)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(command, " --standby"); got != tc.want {
				t.Errorf("standby flag = %v, want %v: %s", got, tc.want, command)
			}
		})
	}
}
