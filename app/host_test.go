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

// A request for a remote child carries no field the worker does not know: an
// older worker answering a newer controller refuses it whole.
func TestHostChildRejectsExtraInput(t *testing.T) {
	for name, input := range map[string]string{
		"unknown field":     `{"token":"placeholder","session":"abcd","grant":"other"}`,
		"multiple requests": `{} {}`,
		"not json":          `token=placeholder`,
	} {
		t.Run(name, func(t *testing.T) {
			err := runHostChild(nil, "child-read", strings.NewReader(input), io.Discard)
			if err == nil || err.Error() != "invalid remote session request" {
				t.Fatalf("child input was not rejected: %v", err)
			}
		})
	}
}
