package app

import (
	"io"
	"strings"
	"testing"
)

func TestHostLaunchRejectsExtraInput(t *testing.T) {
	for name, input := range map[string]string{
		"permission override": `{"token":"placeholder","skip_permissions":true}`,
		"directory override":  `{"token":"placeholder","directory":"/other"}`,
		"multiple requests":   `{} {}`,
		"oversized":           strings.Repeat(" ", (128<<10)+1),
	} {
		t.Run(name, func(t *testing.T) {
			err := runHostLaunch(nil, "launch", strings.NewReader(input), io.Discard)
			if err == nil || err.Error() != "invalid remote launch request" {
				t.Fatalf("launch input was not rejected: %v", err)
			}
		})
	}
}
