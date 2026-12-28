package sessname

import "testing"

func TestOnlyLinks(t *testing.T) {
	for prompt, want := range map[string]bool{
		"https://example.slack.com/archives/C0000000000/p1700000000000000":              true,
		"<https://example.slack.com/archives/C0000000000/p1700000000000000>":            true,
		"https://example.com/a https://example.com/b":                                   true,
		"https://example.slack.com/archives/C0/p1 check this thread out":                true,
		"can you take a look at this? https://github.com/example/repo/issues/12 thanks": true,
		"https://example.slack.com/archives/C0/p1 what alerts do I need to own":         false,
		"https://example.com/a fix the flaky login test":                                false,
		"check this thread out":        false,
		"what alerts do I need to own": false,
		"":                             false,
		"ftp://example.com/file":       false,
	} {
		if got := OnlyLinks(prompt); got != want {
			t.Errorf("OnlyLinks(%q) = %v; want %v", prompt, got, want)
		}
	}
}
