package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A [[work.artifact_hosts]] entry loads into Work.ArtifactHosts and compiles into a page host, a
// config without one loads with none, and a pattern the board cannot use is refused at load with
// the entry and field named.
func TestArtifactHostsLoadAndAreChecked(t *testing.T) {
	const good = `
[[work.artifact_hosts]]
name = "pages"
publish = 'pagectl (pages )?publish'
url = 'https://pages\.example\.com/p/(?P<id>[A-Za-z0-9_-]+)'
title = '"title":\s*"([^"]+)"'
`
	for _, tc := range []struct {
		name    string
		setting string
		hosts   int
		invalid string
	}{
		{name: "none", setting: ``, hosts: 0},
		{name: "empty list", setting: `[work]
artifact_hosts = []`, hosts: 0},
		{name: "one host", setting: good, hosts: 1},
		{name: "bad url pattern", setting: strings.Replace(good, `[A-Za-z0-9_-]+)`, `[A-Za-z0-9_-]+`, 1), invalid: "work.artifact_hosts[0] (pages).url"},
		{name: "bad publish pattern", setting: strings.Replace(good, `(pages )?`, `(pages `, 1), invalid: "work.artifact_hosts[0] (pages).publish"},
		{name: "no text to pre-check", setting: strings.Replace(good, `'pagectl (pages )?publish'`, `'\S+ \S+'`, 1), invalid: "plain, case-sensitive text"},
		{name: "missing url", setting: strings.Replace(good, "url = ", "# url = ", 1), invalid: "url: set a regular expression"},
		{name: "title without a group", setting: strings.Replace(good, `([^"]+)`, `[^"]+`, 1), invalid: "title: capture the title"},
		{name: "with an id pattern", setting: good + `id = 'review\?artifact=([A-Za-z0-9_]+)'`, hosts: 1},
		{name: "id without a group", setting: good + `id = 'review\?artifact=[A-Za-z0-9_]+'`, invalid: "id: capture the identity"},
		{name: "bad id pattern", setting: good + `id = 'review\?artifact=([A-Za-z0-9_]+'`, invalid: "work.artifact_hosts[0] (pages).id"},
		{name: "unnamed", setting: strings.Replace(good, `name = "pages"`, ``, 1), invalid: "name: give the host a name"},
		{name: "duplicate name", setting: good + good, invalid: `"pages" is already used`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.setting), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadDir(dir)
			if tc.invalid != "" {
				if err == nil || !strings.Contains(err.Error(), tc.invalid) {
					t.Fatalf("error = %v, want one naming %q", err, tc.invalid)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			hosts, err := cfg.Work.PageHosts()
			if err != nil {
				t.Fatal(err)
			}
			if len(hosts) != tc.hosts {
				t.Fatalf("hosts = %d, want %d", len(hosts), tc.hosts)
			}
			if tc.hosts == 1 {
				h := hosts[0]
				if h.Name != "pages" || string(h.PublishMark) != "pagectl " || string(h.URLMark) != "https://pages.example.com/p/" {
					t.Errorf("host = %s, marks %q and %q", h.Name, h.PublishMark, h.URLMark)
				}
			}
		})
	}
}
