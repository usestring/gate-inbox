package pigate

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/store"
)

func bashCall(command string) grant.Call {
	return grant.Call{Tool: "Bash", Input: map[string]any{"command": command}}
}

// Each command that changes something past this machine is a production
// change, named as the ask names it, wherever on the line and behind
// whatever runner it sits.
func TestProductionChangeFindsWritesPastThisMachine(t *testing.T) {
	for command, want := range map[string]string{
		"git push": "git push",
		"git -C ../repo -c push.default=current push": "git push",
		"git send-email 0001.patch":                   "git send-email",
		"gh pr create --fill":                         "gh pr create",
		"gh -R o/r pr comment 12 --body hi":           "gh pr comment",
		"gh issue create --title t --body b":          "gh issue create",
		"gh release create v1":                        "gh release create",
		"gh repo deploy-key add key.pub":              "gh repo deploy-key add",
		"gh api -X POST repos/o/r/issues":             "gh api POST repos/o/r/issues",
		"gh api repos/o/r/issues -f title=x":          "gh api POST repos/o/r/issues",
		"gh api graphql -f query='mutation { x }'":    "gh api",
		"curl -d x=1 https://example.com/api":         "an outbound HTTP write",
		"wget --post-data=x https://example.com":      "an outbound HTTP write",
		"doppler secrets set FOO=bar":                 "doppler secrets set",
		"docker push registry.example.com/app":        "docker push",
		"docker buildx build --push -t app .":         "docker buildx --push",
		"npm publish":                                 "npm publish",
		"terraform -chdir=infra apply":                "terraform apply",
		"terraform state rm aws_s3_bucket.b":          "terraform state rm",
		"pulumi up --yes":                             "pulumi up",
		"vercel":                                      "a deploy (vercel)",
		"vercel --prod":                               "vercel --prod",
		"railway up":                                  "railway up",
		"heroku config:set FOO=1 -a app":              "heroku config:set",
		"kubectl --context prod apply -f x.yaml":      "a cluster change",
		"helm upgrade api ./chart":                    "a cluster change",
		// Behind a runner, a shell or another program's command.
		"env FOO=1 git push":                                 "git push",
		"timeout 60 git push origin feat/x":                  "git push",
		"echo 12 | xargs -I{} gh pr comment {} --body hi":    "gh pr comment",
		"sh -c 'git push origin feat/x'":                     "git push",
		`bash -lc "gh pr create --fill"`:                     "gh pr create",
		"eval 'git push'":                                    "git push",
		`find . -name x -exec gh pr comment 12 --body hi \;`: "gh pr comment",
		"npx vercel":                  "a deploy (vercel)",
		"npm exec -- npm publish":     "npm publish",
		"doppler run -- git push":     "git push",
		"go test ./... && git push":   "git push",
		"if true; then git push; fi":  "git push",
		"echo $(gh pr create --fill)": "gh pr create",
	} {
		what, ok := productionChange(bashCall(command))
		if !ok || !strings.Contains(what, want) {
			t.Errorf("%q: %q, %v; want a production change naming %q", command, what, ok, want)
		}
	}
}

// A read, a dry run, a local change and a line the parser cannot read are no
// production change: the danger list, groups and classifier decide them.
func TestProductionChangeLeavesTheRest(t *testing.T) {
	for _, command := range []string{
		"",
		"git status",
		"git push --dry-run origin feat/x",
		"git push -n",
		"git commit -m 'push it'",
		"git log origin/main..HEAD",
		"gh pr view 12",
		"gh pr list --search 'is:open'",
		"gh api repos/o/r/pulls",
		"gh api -X GET search/issues -f q=x",
		"gh api graphql -f query='query { viewer { login } }'",
		"curl https://example.com",
		"doppler secrets get FOO --plain",
		"docker build -t app .",
		"npm publish --dry-run",
		"npm test",
		"terraform plan",
		"pulumi preview",
		"vercel logs app",
		"railway logs",
		"kubectl get pods",
		"helm list",
		"echo git push",
		"git push 'unterminated",
	} {
		if what, ok := productionChange(bashCall(command)); ok {
			t.Errorf("%q: production change %q, want none", command, what)
		}
	}
	if what, ok := productionChange(grant.Call{Tool: "Read", Input: map[string]any{"file_path": "git push"}}); ok {
		t.Errorf("a Read call: production change %q, want none", what)
	}
}

// A production change no rule settled asks, inside the sandbox or out, with
// the classifier never asked: no verdict runs it.
func TestDecideAsksAboutAProductionChange(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	asked := 0
	env := groupEnv(t, true, []Rules{}, &asked)
	for command, want := range map[string]string{
		"git push origin feat/x":               "production change: git push, and no standing push rule covers this repository",
		"go test ./... && git push":            "production change: git push, and no standing push rule covers this repository",
		"go test ./... && gh pr create --fill": "production change: gh pr create, and no allow rule, grant or operation rule covers it",
		"gh issue comment 12 --body hi":        "production change: gh issue comment, and no allow rule",
		"doppler secrets set FOO=bar":          "production change: a secret or config change (doppler secrets set), and no allow rule",
		"railway up":                           "production change: a deploy (railway up)",
		"docker buildx build --push -t a .":    "production change: an image publish (docker buildx --push)",
		"pulumi up --yes":                      "production change: an infrastructure change (pulumi up)",
	} {
		asked = 0
		d := Decide(env, bashReq(cwd, command))
		if d.Decision != Ask || asked != 0 || !strings.HasPrefix(d.Reason, want) {
			t.Errorf("%q: %+v (classifier asked %d), want an ask beginning %q", command, d, asked, want)
		}
	}
	// The dialog still offers the rule that would settle it next time.
	for _, command := range []string{"git push origin feat/x", "gh issue comment 12 --body hi"} {
		if d := Decide(env, bashReq(cwd, command)); d.Suggestion == "" {
			t.Errorf("%q: %+v, want a suggested rule", command, d)
		}
	}
	d := Decide(env, outsideReq(cwd, "go test ./... && gh pr create --fill"))
	if want := "production change: gh pr create, outside the sandbox (requested by the model), and no allow rule"; d.Decision != Ask || asked != 0 || !strings.HasPrefix(d.Reason, want) {
		t.Errorf("outside the sandbox: %+v (classifier asked %d), want an ask beginning %q", d, asked, want)
	}
	// Excluding a command from the sandbox allows nothing on its own.
	excluded := []Rules{{Source: Source{Label: "project settings", Base: cwd, Project: true}, Excluded: []string{"git push:*"}}}
	d = Decide(groupEnv(t, true, excluded, &asked), outsideReq(cwd, "git push origin feat/x"))
	if d.Decision != Ask || asked != 0 || !strings.Contains(d.Reason, "production change: git push, outside the sandbox") {
		t.Errorf("an excluded push: %+v (classifier asked %d), want the production ask", d, asked)
	}
}

// A dialog approval naming the call, or an operation rule, settles a
// production change on the warn list before it is one; a wildcard allow rule
// or approval does not, and the danger list still denies what it names.
func TestDecideLetsRulesSettleAProductionChange(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	asked := 0
	wildcards := []string{"Bash(git push:*)", "Bash(gh pr create:*)"}
	ruled := groupEnv(t, true, sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": wildcards}}), &asked)
	approvedAny := groupEnv(t, true, []Rules{}, &asked)
	approvedAny.Approvals = wildcards
	approved := groupEnv(t, true, []Rules{}, &asked)
	approved.Approvals = []string{"Bash(git push origin feat/x)", "Bash(gh pr create --fill)"}
	operated := groupEnv(t, true, []Rules{}, &asked)
	operated.OperationRules = func(call grant.Call) []store.PiOperationRule {
		return []store.PiOperationRule{store.PiReadOnly}
	}
	for name, env := range map[string]Env{"an exact approval": approved, "an operation rule": operated} {
		for _, command := range []string{"git push origin feat/x", "gh pr create --fill"} {
			if d := Decide(env, bashReq(cwd, command)); d.Decision != Allow || asked != 0 {
				t.Errorf("%s, %q: %+v (classifier asked %d), want allowed", name, command, d, asked)
			}
		}
	}
	for name, env := range map[string]Env{"an allow rule": ruled, "a wildcard approval": approvedAny} {
		for _, command := range []string{"git push origin feat/x", "gh pr create --fill"} {
			if d := Decide(env, bashReq(cwd, command)); d.Decision == Allow {
				t.Errorf("%s, %q: %+v, want it left to the gate", name, command, d)
			}
		}
	}
	asked = 0

	stubGit(t, "main", "PRIVATE")
	for _, command := range []string{"git push --force origin feat/x", "git push"} {
		if d := Decide(approved, bashReq(cwd, "go build ./... && "+command)); d.Decision != Deny || !strings.Contains(d.Reason, "danger list") {
			t.Errorf("%q: %+v, want the danger list's deny", command, d)
		}
	}
}
