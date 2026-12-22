package pigate

import (
	"strings"
	"testing"
)

// A routine cluster, infrastructure or aws change is off the danger list: it
// asks as a production change, without the classifier, and its dialog offers
// to remember the command through the word that made it a change.
func TestDecideAsksAboutRoutineCloudChanges(t *testing.T) {
	cwd := t.TempDir()
	asked := 0
	env := groupEnv(t, true, []Rules{}, &asked)
	for command, want := range map[string]string{
		"kubectl rollout restart deployment/api":            "Bash(kubectl rollout:*)",
		"kubectl -n web delete pod api-0":                   "Bash(kubectl -n web delete:*)",
		"kubectl apply -f deploy.yaml":                      "Bash(kubectl apply:*)",
		"kubectl scale deploy/api --replicas=3":             "Bash(kubectl scale:*)",
		"oc rollout restart dc/api":                         "Bash(oc rollout:*)",
		"helm install api ./chart":                          "Bash(helm install:*)",
		"helm upgrade api ./chart --set image.tag=v2":       "Bash(helm upgrade:*)",
		"helm rollback api 2":                               "Bash(helm rollback:*)",
		"helm delete api":                                   "Bash(helm delete:*)",
		"helm uninstall api":                                "Bash(helm uninstall:*)",
		"terraform apply -auto-approve":                     "Bash(terraform apply:*)",
		"terraform -chdir=infra destroy":                    "Bash(terraform -chdir=infra destroy:*)",
		"tofu apply":                                        "Bash(tofu apply:*)",
		"terraform state rm aws_s3_bucket.b":                "Bash(terraform state rm:*)",
		"aws s3 rm s3://demo-bucket/key.txt":                "Bash(aws s3 rm:*)",
		"aws s3 rm s3://demo-bucket/logs/ --recursive":      "Bash(aws s3 rm:*)",
		"aws s3 rb s3://demo-bucket --force":                "Bash(aws s3 rb:*)",
		"aws --profile demo s3 rm s3://demo-bucket/k":       "Bash(aws --profile demo s3 rm:*)",
		"aws logs delete-log-group --log-group-name x":      "Bash(aws logs delete-log-group:*)",
		"aws dynamodb delete-table --table-name demo":       "Bash(aws dynamodb delete-table:*)",
		"aws iam create-role --role-name deploy":            "Bash(aws iam create-role:*)",
		"aws --region us-east-1 iam get-role --role-name x": "Bash(aws --region us-east-1 iam get-role:*)",
	} {
		if why, ok := dangerous(bashCall(command)); ok {
			t.Errorf("%q: the danger list matches %q, want it left to the production ask", command, why)
		}
		asked = 0
		d := Decide(env, bashReq(cwd, command))
		if d.Decision != Ask || asked != 0 || !strings.HasPrefix(d.Reason, "production change: ") || d.Suggestion != want {
			t.Errorf("%q: %+v (classifier asked %d), want a production ask offering %s", command, d, asked, want)
		}
	}
}

// The rest of each tool's changes stay on the danger list, as does a line that
// chains one onto an asked-about change.
func TestDangerListKeepsOtherCloudChanges(t *testing.T) {
	for command, want := range map[string]string{
		"kubectl -n web exec -it api-0 -- sh":                "kubectl exec",
		"kubectl patch deploy api -p '{}'":                   "kubectl patch",
		"kubectl drain node-1":                               "kubectl drain",
		"terraform import aws_s3_bucket.b demo":              "terraform import",
		"terraform state mv a.b a.c":                         "terraform mv",
		"terraform state push x.tfstate":                     "terraform push",
		"aws s3 cp ./build s3://demo-bucket/ --recursive":    "a cloud upload",
		"aws s3 mv s3://demo-bucket/a s3://demo-bucket/b":    "aws mv",
		"aws s3 sync ./site s3://demo-bucket --delete":       "a cloud upload",
		"aws ec2 terminate-instances --instance-ids i-0":     "aws terminate-instances",
		"aws s3api put-object --bucket b --key k":            "aws put-object",
		"aws s3 rm s3://demo-bucket/k && aws s3 cp x s3://b": "a cloud upload",
		"gcloud storage rm gs://demo-bucket/k":               "gcloud rm",
		"az group delete -n demo":                            "az delete",
	} {
		if why, ok := dangerous(bashCall(command)); !ok || !strings.Contains(why, want) {
			t.Errorf("%q: %q, %v; want the danger list to match %q", command, why, ok, want)
		}
	}
}

// Approving the dialog's rule lets the same kind of change through for the
// rest of the session, and only that kind: a neighbour the danger list
// denies is still denied.
func TestApprovedCloudChangeIsRememberedNarrowly(t *testing.T) {
	cwd := t.TempDir()
	asked := 0
	for _, c := range []struct{ first, again, neighbour string }{
		{"aws s3 rm s3://demo-bucket/a", "aws s3 rm s3://demo-bucket/b --recursive", "aws s3 cp ./a s3://demo-bucket/a"},
		{"kubectl -n web delete pod api-0", "kubectl -n web delete pod api-1", "kubectl -n web exec api-0 -- sh"},
		{"terraform state rm a.b", "terraform state rm a.c", "terraform state mv a.b a.c"},
		{"aws iam get-role --role-name x", "aws iam get-role --role-name y", "aws iam create-access-key --user-name y"},
	} {
		env := groupEnv(t, true, []Rules{}, &asked)
		rule := Decide(env, bashReq(cwd, c.first)).Suggestion
		if rule == "" {
			t.Fatalf("%q: no rule offered", c.first)
		}
		env.Approvals = []string{rule}
		if d := Decide(env, bashReq(cwd, c.again)); d.Decision != Allow || !strings.Contains(d.Reason, "approved at this session's dialog") {
			t.Errorf("%q after approving %s: %+v, want allowed", c.again, rule, d)
		}
		if d := Decide(env, bashReq(cwd, c.neighbour)); d.Decision == Allow {
			t.Errorf("%q after approving %s: %+v, want it not allowed", c.neighbour, rule, d)
		}
	}
}

// A production change's rule runs through the word that makes it one and is
// never shorter than the first word or two, which every other command keeps.
// A production ask outside the sandbox still offers none.
func TestSuggestRemembersAProductionChangeByItsVerb(t *testing.T) {
	for command, want := range map[string]string{
		"git push origin feat/x":               "Bash(git push:*)",
		"vercel deploy --prod":                 "Bash(vercel deploy:*)",
		"curl -X POST https://example.com/api": "Bash(curl -X POST:*)",
		"timeout 60 kubectl delete pod x":      "Bash(timeout 60 kubectl delete:*)",
		"go test ./...":                        "Bash(go test:*)",
		"aws s3 ls s3://demo-bucket":           "Bash(aws s3:*)",
		"aws s3 rm s3://demo-bucket/k && ls":   "",
	} {
		if got := suggest(bashCall(command)); got != want {
			t.Errorf("%q: %q, want %q", command, got, want)
		}
	}
	asked := 0
	d := Decide(groupEnv(t, true, []Rules{}, &asked), outsideReq(t.TempDir(), "kubectl rollout restart deployment/api"))
	if d.Decision != Ask || d.Suggestion != "" {
		t.Errorf("outside the sandbox: %+v, want an ask offering no rule", d)
	}
}
