// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"slices"
	"strings"
	"testing"
)

// jobsBase is a project with one job template, a `prod` egress profile it runs under, and a coder template that may request it.
const jobsBase = `
secret_key: env/KEY
egress:
  default:
    services:
      github: env/GH_TOKEN
  prod:
    services:
      db: { hosts: [db.example.com], placeholder: DB_URL, headers: [X-Key], credential: env/PROD_DB_URL }
agents:
  coder: { harness: custom, image: alpine, jobs: [prod-deploy] }
jobs:
  prod-deploy:
    image: alpine:3
    egress: prod
    secrets:
      env/DEPLOY_KEY: "SSH private key for deploy@prod, PEM"
    services:
      db: "the production database"
`

func TestAJobTemplateResolvesWithItsDefaults(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), jobsBase)
	job, ok := resolved.Jobs["prod-deploy"]
	if !ok {
		t.Fatal("no resolved job template")
	}
	if job.Image != "alpine:3" || job.Timeout != DefaultJobTimeout || job.Egress != "prod" || job.Runtime != nil || job.Resources != (Resources{}) {
		t.Errorf("job = %+v, want alpine:3, 10m, profile prod, no resources and the engine's default runtime", job)
	}
	if got := job.Secrets["env/DEPLOY_KEY"]; got != "SSH private key for deploy@prod, PEM" {
		t.Errorf("secrets = %v", job.Secrets)
	}
	if got := job.Services["db"]; got != "the production database" {
		t.Errorf("services = %v", job.Services)
	}
	if !slices.Equal(resolved.Agents["coder"].Jobs, []string{"prod-deploy"}) {
		t.Errorf("the template's jobs = %v", resolved.Agents["coder"].Jobs)
	}
}

func TestAJobTemplateDefaultsToTheDefaultEgressProfile(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), `
agents:
  coder: { harness: custom, image: alpine, jobs: [j] }
jobs:
  j:
    image: alpine:3
`)
	if got := resolved.Jobs["j"].Egress; got != defaultProfile {
		t.Errorf("egress = %q, want %q", got, defaultProfile)
	}
}

func TestAJobsSecretListIsItsDeclaration(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), jobsBase)
	// DEPLOY_KEY is referred to by no egress profile or ssh server: the job's list declares it, so it is read like every secret.
	if got := resolved.Secrets["env/DEPLOY_KEY"]; got != (SecretRef{Vault: "env", Name: "DEPLOY_KEY", Backend: "env"}) {
		t.Errorf("secrets = %v", resolved.Secrets)
	}
	if vault := resolved.Vaults[EnvVault]; !slices.Contains(vault.Secrets, "DEPLOY_KEY") {
		t.Errorf("the env vault does not list it: %v", vault.Secrets)
	}
}

func TestAJobRuntimeTakesATemplatesShortAndLongForms(t *testing.T) {
	for _, runtime := range []string{"kata", "{name: kata}"} {
		yaml := strings.Replace(jobsBase, "    image: alpine:3\n", "    image: alpine:3\n    runtime: "+runtime+"\n", 1)
		resolved, _ := mustResolve(t, t.TempDir(), yaml)
		if job := resolved.Jobs["prod-deploy"]; job.Runtime == nil || job.Runtime.Name != "kata" {
			t.Errorf("runtime %q resolved to %+v, want kata", runtime, job.Runtime)
		}
	}
}

func TestAJobTemplateResolvesItsResourcesLikeATemplates(t *testing.T) {
	yaml := strings.Replace(jobsBase, "    image: alpine:3\n", "    image: alpine:3\n    resources: { cpus: 1.5, memory: 512m, pids: 64 }\n", 1)
	resolved, _ := mustResolve(t, t.TempDir(), yaml)
	if got := resolved.Jobs["prod-deploy"].Resources; got != (Resources{CPUs: 1.5, Memory: "512m", Pids: 64}) {
		t.Errorf("resources = %+v", got)
	}
}

func TestAJobTemplateResourcesAreValidatedLikeATemplates(t *testing.T) {
	with := func(resources string) string {
		return strings.Replace(jobsBase, "    image: alpine:3\n", "    image: alpine:3\n    resources: "+resources+"\n", 1)
	}
	for resources, want := range map[string]string{
		"{ cpus: -1 }":     `job "prod-deploy": resources.cpus must not be negative`,
		"{ memory: lots }": `job "prod-deploy": resources.memory "lots" is not a size like 512m or 4g`,
		"{ memory: -4g }":  `job "prod-deploy": resources.memory "-4g" is not a size like 512m or 4g`,
		"{ pids: -1 }":     `job "prod-deploy": resources.pids must not be negative`,
	} {
		wantProblems(t, t.TempDir(), with(resources), want)
	}
}

func TestAJobWithARuntimeAndACPUCountNeedsMemory(t *testing.T) {
	with := func(extra string) string {
		return strings.Replace(jobsBase, "    image: alpine:3\n", "    image: alpine:3\n"+extra, 1)
	}
	wantProblems(t, t.TempDir(), with("    runtime: kata\n    resources: { cpus: 2 }\n"),
		`job "prod-deploy": resources.cpus needs resources.memory when a template names a runtime (kata): egzo cannot tell its kind, and Kata's VM does not start without both`)
	mustResolve(t, t.TempDir(), with("    runtime: kata\n    resources: { cpus: 2, memory: 2g }\n"))
	mustResolve(t, t.TempDir(), with("    resources: { cpus: 2 }\n"))
}

func TestAJobTemplateRefusesWhatCannotWork(t *testing.T) {
	with := func(old, new string) string { return strings.Replace(jobsBase, old, new, 1) }
	cases := []struct{ name, yaml, want string }{
		{"no image", with("    image: alpine:3\n", ""), "image or build is required"},
		{"an image with a space", with("image: alpine:3", `image: alpine 3`), "not an image name"},
		{"a bad timeout", with("    image: alpine:3\n", "    image: alpine:3\n    timeout: soon\n"), "timeout"},
		{"a negative timeout", with("    image: alpine:3\n", "    image: alpine:3\n    timeout: -1m\n"), "timeout"},
		{"a runtime disk", with("    image: alpine:3\n", "    image: alpine:3\n    runtime: {name: kata, disk: 8GB}\n"), "disk"},
		{"a runtime without a name", with("    image: alpine:3\n", "    image: alpine:3\n    runtime: {}\n"), "runtime needs the name"},
		{"an unknown egress profile", with("    egress: prod\n", "    egress: ghost\n"), `egress profile "ghost"`},
		{"its own secret key", with("env/DEPLOY_KEY:", "env/KEY:"), "secret key"},
		{"an unknown vault", with("env/DEPLOY_KEY:", "ghost/DEPLOY_KEY:"), `unknown vault "ghost"`},
		{"a reference without a vault", with("env/DEPLOY_KEY:", "DEPLOY_KEY:"), "invalid secret reference"},
		{"a secret without a description", with(`env/DEPLOY_KEY: "SSH private key for deploy@prod, PEM"`, `env/DEPLOY_KEY: ""`), "needs a description"},
		{"an unknown service", with(`      db: "the production database"`, `      nope: "x"`), `"nope" is not a service`},
		{"a service without a description", with(`      db: "the production database"`, `      db: ""`), "needs a description"},
		{"a service of another profile", with("    egress: prod\n", "    egress: default\n"), `"db" is not a service the job's egress profile "default" declares`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { wantProblems(t, t.TempDir(), c.yaml, c.want) })
	}
}

func TestAnEmptyJobsSectionIsNoJobs(t *testing.T) {
	for _, jobs := range []string{"jobs: {}\n", "jobs:\n"} {
		resolved, _ := mustResolve(t, t.TempDir(), "agents:\n  coder: { harness: custom, image: alpine }\n"+jobs)
		if resolved.Jobs != nil {
			t.Errorf("%q: jobs = %v, want none", jobs, resolved.Jobs)
		}
	}
}

func TestAnAgentJobsListNeedsAJobsSection(t *testing.T) {
	wantProblems(t, t.TempDir(), "agents:\n  coder: { harness: custom, image: alpine, jobs: [deploy] }\n",
		`agent "coder": jobs "deploy", which is not a job template of this project`)
}

func TestAJobRefusesAnOAuthService(t *testing.T) {
	// A job has no sign-in: the proxy would have no token to put in the stand-in's place.
	wantProblems(t, t.TempDir(), `
secret_key: env/KEY
egress:
  prod:
    services:
      login: { hosts: [example.com], credential: { method: oauth, token_url: https://example.com/token } }
agents:
  coder: { harness: custom, image: alpine, jobs: [deploy] }
jobs:
  deploy:
    image: alpine:3
    egress: prod
    services: { login: "the team's sign-in" }
`, "is an OAuth service")
}

func TestAJobServiceNeedsACredential(t *testing.T) {
	yaml := strings.Replace(jobsBase, "  prod:\n    services:\n", "  prod:\n    services:\n      bare: { hosts: [x.example.com] }\n", 1)
	yaml = strings.Replace(yaml, "      db: \"the production database\"", "      bare: \"a bare service\"", 1)
	wantProblems(t, t.TempDir(), yaml, `"bare" is declared without a credential`)
}

func TestAnAgentRequestsOnlyJobTemplatesOfTheProject(t *testing.T) {
	wantProblems(t, t.TempDir(), strings.Replace(jobsBase, "jobs: [prod-deploy]", "jobs: [mail]", 1),
		`agent "coder": jobs "mail", which is not a job template of this project`)
	wantProblems(t, t.TempDir(), strings.Replace(jobsBase, "jobs: [prod-deploy]", "jobs: [prod-deploy, prod-deploy]", 1),
		`agent "coder": jobs "prod-deploy" twice`)
}

func TestAJobTemplateNameIsAPlainName(t *testing.T) {
	wantProblems(t, t.TempDir(), strings.Replace(jobsBase, "  prod-deploy:\n", "  'deploy prod':\n", 1), "job", "name")
}

// The settings that give an agent extra privileges cannot appear under a job template: the parser refuses them, with a reason.
func TestAJobTemplateRefusesAgentOnlyKeys(t *testing.T) {
	for _, key := range []string{"drop_capabilities", "cap_add", "security_opt", "workspaces", "ports", "browser"} {
		t.Run(key, func(t *testing.T) {
			_, err := Parse([]byte("jobs:\n  prod-deploy:\n    " + key + ": x\n"))
			if err == nil {
				t.Fatalf("Parse accepted %s under a job template", key)
			}
			if !strings.Contains(err.Error(), `unknown key "`+key+`"`) {
				t.Errorf("error %q does not name %q", err, key)
			}
		})
	}
}
