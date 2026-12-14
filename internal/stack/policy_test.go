// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"maps"
	"slices"
	"time"

	"github.com/egzo-ai/egzo/internal/engine"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/proxy"
)

func policyProject() *config.Resolved {
	return &config.Resolved{
		Agents: map[string]config.ResolvedAgent{
			"coder":  {Egress: "default"},
			"review": {Egress: "tight"},
		},
		Egress: map[string]*config.ResolvedProfile{
			"default": {
				Allow: []string{"pypi.org"},
				Services: map[string]*config.ResolvedService{
					"anthropic": {Hosts: []string{"api.anthropic.com"}, Placeholder: "VAR_1", Headers: []string{"x-api-key"}, Credential: secretCredential("main/KEY")},
					"plain":     {Hosts: []string{"docs.example"}, Inspect: true},
				},
			},
			"tight": {},
		},
	}
}

func TestBuildPolicy(t *testing.T) {
	policy := BuildPolicy(policyProject(), map[string]string{"main/KEY": "s3cret"})

	coder := policy.Profiles["default"]
	if !reflect.DeepEqual(coder.Allow, []string{"pypi.org"}) {
		t.Errorf("default = %+v", coder)
	}
	want := []proxy.Service{
		{Name: "anthropic", Hosts: []string{"api.anthropic.com"}, Headers: []string{"x-api-key"}, Secret: "s3cret"},
		{Name: "plain", Hosts: []string{"docs.example"}, Inspect: true},
	}
	if !reflect.DeepEqual(coder.Services, want) {
		t.Errorf("default services = %+v\nwant %+v", coder.Services, want)
	}

	tight := policy.Profiles["tight"]
	if len(tight.Allow) != 0 || len(tight.Services) != 0 {
		t.Errorf("tight = %+v, want nothing allowed", tight)
	}
	if tight.Allow == nil {
		t.Error("Allow is nil: it would marshal as null instead of []")
	}
}

func TestThePolicyHoldsOnlyTheProfilesSomeAgentUses(t *testing.T) {
	project := policyProject()
	project.Egress["unused"] = &config.ResolvedProfile{Allow: []string{"never.example"}}
	policy := BuildPolicy(project, nil)
	if _, ok := policy.Profiles["unused"]; ok || len(policy.Profiles) != 2 {
		t.Errorf("profiles = %v", policy.Profiles)
	}
}

func TestThePolicyCarriesTheJobTemplatesAndTheirSecretValues(t *testing.T) {
	project := policyProject()
	project.Secrets = map[string]config.SecretRef{
		"main/DEPLOY_KEY": {Vault: "main", Name: "DEPLOY_KEY", Backend: "env"},
	}
	project.Egress["jobnet"] = &config.ResolvedProfile{Allow: []string{"db.example.com"}}
	project.Jobs = map[string]config.ResolvedJob{"prod-deploy": {
		Image: "alpine:3", Timeout: "10m", Egress: "jobnet",
		Secrets:  map[string]string{"main/DEPLOY_KEY": "for the deploy"},
		Services: map[string]string{"db": "the production database"},
	}}
	policy := BuildPolicy(project, map[string]string{"main/DEPLOY_KEY": "s3cret"})

	job, ok := policy.Jobs["prod-deploy"]
	if !ok {
		t.Fatalf("jobs = %v", policy.Jobs)
	}
	if job.Profile != "jobnet" || job.TimeoutMs != (10*time.Minute).Milliseconds() {
		t.Errorf("job = %+v, want the template's profile and timeout", job)
	}
	if job.Secrets["main/DEPLOY_KEY"] != "s3cret" {
		t.Errorf("the policy holds no value for the job's secret: %v", job.Secrets)
	}
	if !slices.Equal(job.Services, []string{"db"}) {
		t.Errorf("services = %v, want the template's allowed names", job.Services)
	}
	if _, ok := policy.Profiles["jobnet"]; !ok {
		t.Error("a profile only a job runs under is not in the policy")
	}
}

func TestTheBindingOfAnInstanceHoldsNoSecret(t *testing.T) {
	binding := BindingFor("01JBX7Q0000000000000000000", "tok", "default")
	if binding.Token != "tok" || binding.Profile != "default" {
		t.Errorf("binding = %+v", binding)
	}
}

func TestBuildPolicyDoesNotAliasTheProfile(t *testing.T) {
	project := policyProject()
	policy := BuildPolicy(project, nil)
	profile := policy.Profiles["default"]
	profile.Allow[0] = "mutated.example"
	if project.Egress["default"].Allow[0] != "pypi.org" {
		t.Error("mutating the policy changed the resolved profile")
	}
}

func TestBuildPolicyHash(t *testing.T) {
	secrets := map[string]string{"main/KEY": "one"}
	base := BuildPolicy(policyProject(), secrets)

	if base.Hash == "" || len(base.Hash) != 64 {
		t.Fatalf("hash = %q, want a sha256 hex digest", base.Hash)
	}
	if again := BuildPolicy(policyProject(), secrets); again.Hash != base.Hash {
		t.Error("the hash is not deterministic")
	}
	if changed := BuildPolicy(policyProject(), map[string]string{"main/KEY": "two"}); changed.Hash == base.Hash {
		t.Error("a new secret value did not change the hash")
	}
}

func TestResolveSecrets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("EGZO_TEST_KEY", "from-env")
	t.Setenv("EGZO_TEST_EMPTY", "")
	t.Setenv("EGZO_TEST_SECRET_KEY", strings.Repeat("k", 32))

	project := func(names ...string) *config.Resolved {
		services := map[string]*config.ResolvedService{}
		secrets := map[string]config.SecretRef{"v/EGZO_TEST_SECRET_KEY": {Vault: "v", Name: "EGZO_TEST_SECRET_KEY", Backend: "env"}}
		for _, name := range names {
			ref := "v/" + name
			services[ref] = &config.ResolvedService{Placeholder: "VAR_2", Headers: []string{"H"}, Credential: secretCredential(ref)}
			secrets[ref] = config.SecretRef{Vault: "v", Name: name, Backend: "env"}
		}
		return &config.Resolved{
			SecretKey: "v/EGZO_TEST_SECRET_KEY",
			Secrets:   secrets,
			Agents:    map[string]config.ResolvedAgent{"a": {Egress: "default"}},
			Egress:    map[string]*config.ResolvedProfile{"default": {Services: services}},
		}
	}

	t.Run("reads the environment backend", func(t *testing.T) {
		got, err := ResolveSecrets(project("EGZO_TEST_KEY"), dir)
		if err != nil {
			t.Fatal(err)
		}
		if want := map[string]string{"v/EGZO_TEST_KEY": "from-env", "v/EGZO_TEST_SECRET_KEY": strings.Repeat("k", 32)}; !reflect.DeepEqual(got, want) {
			t.Errorf("secrets = %v, want %v", got, want)
		}
	})

	t.Run("only secrets that are injected are read", func(t *testing.T) {
		p := project("EGZO_TEST_KEY", "EGZO_TEST_MISSING")
		delete(p.Egress["default"].Services, "v/EGZO_TEST_MISSING")
		if _, err := ResolveSecrets(p, dir); err != nil {
			t.Errorf("an unreferenced missing secret failed the run: %v", err)
		}
	})

	t.Run("reads the secrets a job may request, though no profile swaps them in", func(t *testing.T) {
		t.Setenv("EGZO_TEST_JOB", "job-value")
		p := project()
		p.Secrets["v/EGZO_TEST_JOB"] = config.SecretRef{Vault: "v", Name: "EGZO_TEST_JOB", Backend: "env"}
		p.Jobs = map[string]config.ResolvedJob{"deploy": {Secrets: map[string]string{"v/EGZO_TEST_JOB": "a secret a job may request"}}}
		got, err := ResolveSecrets(p, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got["v/EGZO_TEST_JOB"] != "job-value" {
			t.Errorf("the job's secret is not read: %v", got)
		}

		p.Secrets["v/EGZO_TEST_JOB_MISSING"] = config.SecretRef{Vault: "v", Name: "EGZO_TEST_JOB_MISSING", Backend: "env"}
		p.Jobs["deploy"] = config.ResolvedJob{Secrets: map[string]string{"v/EGZO_TEST_JOB_MISSING": "gone"}}
		_, err = ResolveSecrets(p, dir)
		if err == nil || !strings.Contains(err.Error(), "secret v/EGZO_TEST_JOB_MISSING (a job may request it)") {
			t.Errorf("a missing job secret did not fail the run: %v", err)
		}
	})

	t.Run("reads the services of a profile only a job runs under", func(t *testing.T) {
		t.Setenv("EGZO_TEST_JOB_SERVICE", "job-service")
		p := project()
		p.Secrets["v/EGZO_TEST_JOB_SERVICE"] = config.SecretRef{Vault: "v", Name: "EGZO_TEST_JOB_SERVICE", Backend: "env"}
		p.Egress["jobnet"] = &config.ResolvedProfile{Services: map[string]*config.ResolvedService{
			"echo": {Placeholder: "VAR", Headers: []string{"H"}, Credential: secretCredential("v/EGZO_TEST_JOB_SERVICE")},
		}}
		p.Jobs = map[string]config.ResolvedJob{"deploy": {Egress: "jobnet"}}
		got, err := ResolveSecrets(p, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got["v/EGZO_TEST_JOB_SERVICE"] != "job-service" {
			t.Errorf("the credential of a job's service is not read: %v", got)
		}
	})

	t.Run("reports every unreadable secret", func(t *testing.T) {
		p := project("EGZO_TEST_MISSING", "EGZO_TEST_EMPTY", "viapass")
		p.Secrets["v/viapass"] = config.SecretRef{Vault: "v", Name: "viapass", Backend: "pass"}
		t.Setenv("PATH", t.TempDir())
		_, err := ResolveSecrets(p, dir)
		if err == nil {
			t.Fatal("expected an error")
		}
		for _, fragment := range []string{
			"secret v/EGZO_TEST_MISSING: environment variable EGZO_TEST_MISSING is not set",
			"secret v/EGZO_TEST_EMPTY: environment variable EGZO_TEST_EMPTY is not set",
			"secret v/viapass: `pass` was not found on PATH",
		} {
			if !strings.Contains(err.Error(), fragment) {
				t.Errorf("error %q does not contain %q", err, fragment)
			}
		}
	})
}

func placeholderProject() *config.Resolved {
	return &config.Resolved{
		Agents: map[string]config.ResolvedAgent{"coder": {Egress: "default"}},
		Egress: map[string]*config.ResolvedProfile{
			"default": {Services: map[string]*config.ResolvedService{
				"tokens": {Hosts: []string{"api.example"}, Credential: secretCredential("main/TOK"), Placeholder: "API_TOKEN", Headers: []string{"X-Api-Token"}},
			}},
		},
	}
}

func TestBuildPolicyForAPlaceholderService(t *testing.T) {
	policy := BuildPolicy(placeholderProject(), map[string]string{"main/TOK": "real"})
	got := policy.Profiles["default"].Services[0]
	want := proxy.Service{Name: "tokens", Hosts: []string{"api.example"}, Secret: "real", Headers: []string{"X-Api-Token"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("service = %+v, want %+v: no stand-in, each agent's is derived from the secret key", got, want)
	}
	rotated := BuildPolicy(placeholderProject(), map[string]string{"main/TOK": "other"})
	if rotated.Hash == policy.Hash {
		t.Error("a rotated secret leaves the hash alone")
	}
}

func TestTheStandInsReachTheEnvironmentNotTheSecretAndGitGetsAHelperWhereAServiceAsksForOne(t *testing.T) {
	project := placeholderProject()
	project.Egress["default"].Services["github"] = &config.ResolvedService{Hosts: []string{"github.com", "api.github.com"}, Credential: secretCredential("main/GH"),
		Placeholder: "GH_TOKEN", Headers: []string{"Authorization"}, GitCredentialHelper: &config.GitCredentialHelper{Username: "x-access-token"}}
	project.Egress["default"].Services["forge"] = &config.ResolvedService{Hosts: []string{"git.example.com"}, Credential: secretCredential("main/FORGE"),
		Placeholder: "FORGE_TOKEN", Headers: []string{"Authorization"}, GitCredentialHelper: &config.GitCredentialHelper{Username: "oauth2"}}
	published, err := Publish(project, t.TempDir(), "egzo:test", "", "")
	if err != nil {
		t.Fatal(err)
	}
	view := published.View(map[string]string{"coder-1": "coder"})
	inputs := published.inputs(map[string]string{"coder-1": "coder"}, map[string]string{"coder-1": "tok"}, nil)
	env := map[string]string{"API_TOKEN": "egzo-ph-1", "GH_TOKEN": "egzo-ph-2", "FORGE_TOKEN": "egzo-ph-3"}
	maps.Copy(env, gitCredentialEnv(project.Egress["default"], map[string]string{"github": "GH_TOKEN", "forge": "FORGE_TOKEN", "api": "API_TOKEN"}))
	inputs.StandIns = map[string]map[string]string{"coder-1": env}
	spec, err := agentContainer(view, "", "coder-1", view.Agents["coder-1"], "net", inputs, engine.Identity{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"API_TOKEN=egzo-ph-1", "GH_TOKEN=egzo-ph-2", "GIT_CONFIG_COUNT=3",
		"GIT_CONFIG_KEY_0=credential.https://git.example.com.helper",
		`GIT_CONFIG_VALUE_0=!f() { test "$1" = get && echo username=oauth2 && echo "password=$FORGE_TOKEN"; }; f`,
		"GIT_CONFIG_KEY_1=credential.https://github.com.helper", "GIT_CONFIG_KEY_2=credential.https://api.github.com.helper",
		`GIT_CONFIG_VALUE_1=!f() { test "$1" = get && echo username=x-access-token && echo "password=$GH_TOKEN"; }; f`} {
		if !slices.Contains(spec.Env, want) {
			t.Errorf("env lacks %s: %v", want, spec.Env)
		}
	}
	base, _ := Publish(placeholderProject(), t.TempDir(), "egzo:test", "", "")
	other := placeholderProject()
	other.Egress["default"].Services["tokens"].Placeholder = "OTHER_TOKEN"
	moved, _ := Publish(other, t.TempDir(), "egzo:test", "", "")
	if moved.Templates["coder"].Hash == base.Templates["coder"].Hash {
		t.Error("another variable leaves the hash alone: the instance would keep its stand-in in the old one")
	}
}

func TestBuildPolicyCarriesTheSSHServersOfAProfileWithTheirKey(t *testing.T) {
	project := policyProject()
	project.Egress["default"].SSH = map[string]*config.ResolvedSSH{
		"prod": {Host: "prod.example", Port: 22, User: "deploy", Key: "main/SSH", HostKey: "SHA256:x"},
	}
	policy := BuildPolicy(project, map[string]string{"main/SSH": "KEY-TEXT"})
	want := []proxy.SSHServer{{Name: "prod", Host: "prod.example", Port: 22, User: "deploy", Key: "KEY-TEXT", HostKey: "SHA256:x"}}
	if !reflect.DeepEqual(policy.Profiles["default"].SSH, want) {
		t.Errorf("ssh = %+v", policy.Profiles["default"].SSH)
	}
	if len(policy.Profiles["tight"].SSH) != 0 {
		t.Error("another profile got a server")
	}
}

func TestTheBindingOfAnInstanceCarriesItsSSHIdentityDerivedFromItsToken(t *testing.T) {
	binding := BindingFor("01JBX7Q0000000000000000000", "tok", "default")
	want, _ := proxy.IdentityPublicKey("tok")
	if binding.SSHKey == "" || binding.SSHKey != want {
		t.Errorf("ssh key = %q", binding.SSHKey)
	}
	if other := BindingFor("01JBX7Q0000000000000000001", "other", "default"); other.SSHKey == binding.SSHKey {
		t.Error("two tokens share an identity")
	}
}

func sshProject(vaultName string) *config.Resolved {
	project := policyProject()
	project.Agents = map[string]config.ResolvedAgent{"coder": {Egress: "default"}}
	project.Egress = map[string]*config.ResolvedProfile{"default": {SSH: map[string]*config.ResolvedSSH{"prod": {Host: "h", Port: 22, User: "u", Key: "main/" + vaultName, HostKey: "SHA256:x"}}}}
	project.Secrets = map[string]config.SecretRef{
		"main/" + vaultName:    {Vault: "main", Name: vaultName, Backend: "env"},
		"main/SPEC_SECRET_KEY": {Vault: "main", Name: "SPEC_SECRET_KEY", Backend: "env"},
	}
	project.SecretKey = "main/SPEC_SECRET_KEY"
	return project
}

func TestResolveSecretsReadsAnSSHKeyWithAllItsLines(t *testing.T) {
	_, pem := newTestKey(t)
	t.Setenv("SPEC_SSH_KEY", pem)
	t.Setenv("SPEC_SECRET_KEY", strings.Repeat("k", 32))
	values, err := ResolveSecrets(sshProject("SPEC_SSH_KEY"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if values["main/SPEC_SSH_KEY"] != pem {
		t.Error("the key was altered")
	}
}

func TestResolveSecretsRefusesAKeyItCannotUseWithoutQuotingIt(t *testing.T) {
	for name, value := range map[string]string{
		"garbage":      "not-a-key-but-secret-material",
		"half a key":   "-----BEGIN OPENSSH PRIVATE KEY-----\nsecret-material\n",
		"a public key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMGFJIY0eOCEYAre+qhPAFyN2YPymAD03FxBn1v6yyZz",
	} {
		t.Setenv("SPEC_SSH_KEY", value)
		_, err := ResolveSecrets(sshProject("SPEC_SSH_KEY"), t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "main/SPEC_SSH_KEY") || strings.Contains(err.Error(), "secret-material") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestResolveSecretsRefusesAKeyWithAPassphrase(t *testing.T) {
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKeyWithPassphrase(private, "", []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPEC_SSH_KEY", string(pem.EncodeToMemory(block)))
	_, err = ResolveSecrets(sshProject("SPEC_SSH_KEY"), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "passphrase") {
		t.Errorf("err = %v", err)
	}
}

func newTestKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	signer, _ := ssh.NewSignerFromKey(private)
	return signer, string(pem.EncodeToMemory(block))
}

func secretCredential(ref string) *config.Credential {
	return &config.Credential{Method: config.MethodSecret, Secret: ref}
}
