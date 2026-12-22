package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostRepoMustBeAnAbsolutePath(t *testing.T) {
	for _, tc := range []struct {
		repo, wantErr string
	}{
		{"/Users/me/src/project", ""},
		{"src/project", "hosts.worker.repo: use an absolute path"},
		{"/Users/me/src/pro\nject", "hosts.worker.repo: use an absolute path"},
	} {
		t.Run(tc.repo, func(t *testing.T) {
			dir := t.TempDir()
			text := "[hosts.worker]\nssh = \"worker\"\nrepo = " + quoteTOML(tc.repo) + "\n"
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadDir(dir)
			if tc.wantErr == "" {
				if err != nil || cfg.Hosts["worker"].Repo != tc.repo {
					t.Fatalf("LoadDir = %q, %v", cfg.Hosts["worker"].Repo, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("LoadDir error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func quoteTOML(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}
