package pigate

import (
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/grant"
)

// stubDefault makes branch every remote's default branch.
func stubDefault(t *testing.T, branch string) {
	t.Helper()
	saved := defaultBranch
	t.Cleanup(func() { defaultBranch = saved })
	defaultBranch = func(string, string) string { return branch }
}

func harmlessCall(cwd string) func(string) grant.Call {
	return func(command string) grant.Call {
		return grant.Call{Tool: "Bash", Input: map[string]any{"command": command}, Cwd: cwd,
			Home: filepath.Join(string(filepath.Separator), "home", "gate-inbox-test-user")}
	}
}

// The harmless forms of listed commands are left to the classifier: a dump
// filtered down to counts or names, a deletion of a branch nobody builds
// from, a dry run, a read, a deletion the gate can place in the working or
// temporary directory.
func TestDangerListPassesHarmlessForms(t *testing.T) {
	cwd := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	stubGit(t, "feat/x", "PRIVATE")
	stubDefault(t, "develop")
	call := harmlessCall(cwd)
	for _, command := range []string{
		// Environment dumps whose values a filter drops.
		"env | wc -l", "env | grep -c NODE", "env | grep -q CI", "printenv | cut -d= -f1", "env | cut -d '=' -f 1 -s",
		"env | awk -F= '{print $1}'", "env | sed 's/=.*//'", "env | sed -e 's/=.*/=<set>/'",
		"env | grep '^NODE_'", "env | grep NODE_ENV", "env | grep -E '^(NODE|PI)_'", "env | grep -i '^go'",
		"env | rg '^CARGO_' | head", "timeout 5 env | wc -l", `sh -c "env | wc -l"`,
		// Branches nobody builds from.
		"git branch -d feat/old", "git branch -D feat/old feat/older", "git branch --delete --force fix/x",
		"git branch -f feat/y origin/feat/y", "git branch -dr origin/feat/old", "git branch -M feat/old feat/new",
		"git push origin --delete feat/old", "git push --delete origin feat/old feat/older", "git push origin :feat/old",
		"git push -d origin refs/heads/feat/old",
		// Dry runs and reads.
		"git push --dry-run origin main", "git push -n --force origin main", "npm publish --dry-run",
		"cargo publish --dry-run", "sudo ufw status", "sudo -n ufw status verbose", "sudo systemctl status nginx --no-pager",
		"git config --global --get-urlmatch http.proxy https://example.com", "git config --global get user.email",
		"git config --global user.name", "git config --global --list --show-origin",
		// The names, counts or metadata of a credential file.
		"cut -d= -f1 ~/.bash_secrets", "grep -o '^[A-Za-z_]*=' ~/.bash_secrets", "grep -c . ~/.npmrc",
		"grep -q token ~/.config/gh/hosts.yml", "jq 'keys' ~/.docker/config.json", "jq -r '.auths | keys[]' ~/.docker/config.json",
		"ls -la ~/.ssh", "test -f ~/.ssh/id_ed25519",
		// Deletions the gate can place.
		"rm -rf $TMPDIR/build-cache", `rm -rf "$TMPDIR"/metro-* "${TMPDIR}/react-x"`,
		`python3 -c "import os; os.remove('out/example.tmp')"`, `python3 -c 'import shutil; shutil.rmtree("build", ignore_errors=True)'`,
		`node -e "require('fs'); fs.rmSync('dist', { recursive: true })"`, `python3 -c "from pathlib import Path; Path('a.log').unlink()"`,
		"find ./ -name '*.log' -print0 | xargs -0 rm", "find . -type d | tac | xargs rmdir",
		"find . -type d -empty | grep -v .git | sort -r | xargs rmdir", "find build -name '*.o' -print0 | xargs -0 rm -f",
		"rm /srv/app/node_modules", "unlink ../other/node_modules", "rm -f packages/web/node_modules",
		"find -P . -print0 2>/dev/null | xargs -0 rm 2>/dev/null", "find . -print0 | xargs -0 -iR rm R",
		"find . -print0 | xargs --null --replace=R rm -f R", "find -x . -print0 | xargs -0 -n 10 rm",
		"pnpm publish --dry-run", "env | grep -c NODE 2>/dev/null",
	} {
		if why, ok := dangerous(call(command)); ok {
			t.Errorf("%q listed: %s", command, why)
		}
	}
}

// Each narrowed entry still lists its dangerous form.
func TestDangerListKeepsTheDangerousForms(t *testing.T) {
	cwd := t.TempDir()
	// The temporary directory itself is no deletion inside it.
	t.Setenv("TMPDIR", "/tmp")
	stubGit(t, "feat/x", "PRIVATE")
	stubDefault(t, "develop")
	call := harmlessCall(cwd)
	for _, command := range []string{
		// Dumps that still print values.
		"env", "printenv", "env | sort", "env | grep -i token", "env | grep '^AWS_SECRET'", "env | grep -i proxy",
		"env | grep '^DATABASE_URL'", "env | grep A", "env | grep -v NODE", "env | grep -A3 NODE_", "env | grep NODE_ - .env",
		"env | cut -d= -f2", "env | cut -d: -f1", "env | awk '{print}'", "env | sed 's/=.*/&/'", "env -0 | grep '^NODE_'",
		"env | tee env.txt | wc -l", "env > env.txt", "env | grep $PATTERN", "env | grep NODE_ < .env",
		// Branches others build from, the default branch, and what the gate cannot read.
		"git branch -D main", "git branch -d develop", "git branch -D feat/old release/1.2", "git branch -f main origin/main",
		"git branch -M main", "git branch -D $b", "git branch -dr origin/main", "git branch -m -f feat/x main",
		"git push origin --delete main", "git push origin --delete develop", "git push origin :main", "git push --delete origin",
		"git push origin --delete 'feat/*'", "git push --force origin feat/x", "git push origin +feat/x", "git push origin main",
		// Publishes, writes and status reads that are not.
		"npm publish", "yarn publish --dry-run", "git push -ofn --force origin feat/x", "cargo yank --vers 1.0.0", "sudo ufw enable", "sudo ufw status; sudo rm -rf /srv", "sudo -u root ufw status",
		"sudo systemctl restart nginx", "git config --global user.name Example", "git config --global --unset user.name",
		"git config --global core.hooksPath /dev/null", "git config --global $KEY",
		// Values of credential files.
		"cat ~/.bash_secrets", "cut -d= -f2 ~/.bash_secrets", "cut -s -d= -f1 ~/.ssh/id_rsa", "cut -s -d= -f1 ~/.git-credentials", "cut -d= -f1 ~/.ssh/id_rsa", "grep -o '^[A-Za-z_]*' ~/.bash_secrets",
		"grep TOKEN ~/.bash_secrets", "jq '.auths' ~/.docker/config.json", "grep -o '^[A-Za-z_]*=' ~/.ssh/id_rsa",
		// Deletions the gate cannot place inside the working or temporary directory.
		"rm -rf $TMPDIR", "TMPDIR=/ rm -rf $TMPDIR/x", `n=TMP; declare "${n}DIR=/"; rm -rf $TMPDIR/x`,
		`printf -v "${n}DIR" /; rm -rf $TMPDIR/x`, `export "${n}DIR=/"; sh -c 'rm -rf $TMPDIR/x'`, "export TMPDIR=/srv; rm -rf $TMPDIR/x", "rm -rf ${TMPDIR:-/}/x",
		"source env.sh; rm -rf $TMPDIR/x", "rm -rf $HOME/x",
		`python3 -c "import os; os.remove('/srv/data/x')"`, `python3 -c "import os, sys; os.remove(sys.argv[1])" x`,
		`python3 -c "import os; os.chdir('/srv'); os.remove('x')"`, `python3 -c "import os; os.remove('a'); os.remove(p)"`,
		`python3 -c "import shutil; shutil.rmtree('.')"`, `python3 -c "import shutil; f = shutil.rmtree; f('x')"`,
		"find /srv -name x -print0 | xargs -0 rm", "find . -name x | xargs rm", "find -L . -print0 | xargs -0 rm",
		"find . -print0 | xargs -0 -I{} rm {}/../../x", "find . -print0 | grep -z x | xargs -0 rm", "ls | xargs rm -f",
		"find . -type d | head -c 1 | xargs rmdir", "find . -print0 | xargs -0 -a list rm", "rm -r /srv/app/node_modules",
		"find . -print0 | xargs -0 -iR rm -rf R/../x", "find . -print0 | xargs -0 --replace=R rm -rf R/../x",
		"find . -print0 | xargs -0 -d / rm -rf", "find . -print0 | xargs -0a list rm -rf", "find -f /srv -print0 | xargs -0 rm",
		"find -D tree /srv -print0 | xargs -0 rm", "find -O3 /srv -print0 | xargs -0 rm", "find -files0-from list -print0 | xargs -0 rm",
		"find . -print0 | xargs -0 rm < list", "find . -type d | sort < list | xargs rmdir",
	} {
		if _, ok := dangerous(call(command)); !ok {
			t.Errorf("%q passed the danger list", command)
		}
	}
}
