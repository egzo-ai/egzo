// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestEgressBuiltinServices(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), `
egress:
  default:
    services:
      anthropic: env/KEY
      github: env/OTHER
`)
	services := resolved.Egress["default"].Services

	anthropic := services["anthropic"]
	if !reflect.DeepEqual(anthropic.Hosts, []string{"api.anthropic.com"}) || anthropic.SecretRef() != "env/KEY" {
		t.Errorf("anthropic = %+v", anthropic)
	}
	if anthropic.Placeholder != "ANTHROPIC_API_KEY" || !reflect.DeepEqual(anthropic.Headers, []string{"x-api-key"}) {
		t.Errorf("anthropic = %+v", anthropic)
	}
	github := services["github"]
	if github.Placeholder != "GH_TOKEN" || !reflect.DeepEqual(github.Headers, []string{"Authorization"}) || github.SecretRef() != "env/OTHER" {
		t.Errorf("github = %+v", github)
	}
}

func TestEgressBindingASecretDoesNotMutateTheBuiltin(t *testing.T) {
	mustResolve(t, t.TempDir(), "egress:\n  default:\n    services:\n      anthropic: env/KEY\n")
	if builtinServices["anthropic"].Credential != nil {
		t.Error("the shared built-in service picked up a secret")
	}
	copied, _ := builtinService("anthropic")
	copied.Hosts[0] = "evil.example"
	copied.Headers[0] = "evil"
	if builtinServices["anthropic"].Hosts[0] != "api.anthropic.com" || builtinServices["anthropic"].Headers[0] != "x-api-key" {
		t.Error("builtinService returned a copy that aliases the original")
	}
}

func TestEgressUnknownService(t *testing.T) {
	wantProblems(t, t.TempDir(), "egress:\n  default:\n    services:\n      anthropc: env/KEY\n",
		`unknown service "anthropc" (did you mean "anthropic"?)`)
	wantProblems(t, t.TempDir(), "egress:\n  default:\n    services:\n      kubernetes: env/KEY\n",
		`unknown service "kubernetes" (built-in services: anthropic, anthropic-oauth, chatgpt, claude, github, openai, opencode)`)
}

func TestEgressEmptyServiceEntryIsRejected(t *testing.T) {
	wantProblems(t, t.TempDir(), "egress:\n  default:\n    services:\n      anthropic:\n", "invalid secret reference")
}

func TestEgressSecretReferences(t *testing.T) {
	cases := []struct{ name, ref, want string }{
		{"no slash", "KEY", "invalid secret reference"},
		{"an env secret name with a slash", "env/KEY/x", `the name "KEY/x" is not an environment variable name`},
		{"empty vault", "/KEY", "invalid secret reference"},
		{"empty secret", "env/", "invalid secret reference"},
		{"unknown vault", "ghost/KEY", `unknown vault "ghost"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantProblems(t, t.TempDir(), "egress:\n  default:\n    services:\n      anthropic: "+c.ref+"\n", c.want)
		})
	}
}

func TestEgressCustomServices(t *testing.T) {
	t.Run("definition with a placeholder in a header", func(t *testing.T) {
		resolved, _ := mustResolve(t, t.TempDir(), `
egress:
  default:
    services:
      internal:
        hosts: [api.internal.example]
        placeholder: INTERNAL_TOKEN
        headers: [X-Token]
        credential: env/KEY
        inspect: true
`)
		got := resolved.Egress["default"].Services["internal"]
		want := &ResolvedService{
			Hosts:       []string{"api.internal.example"},
			Placeholder: "INTERNAL_TOKEN",
			Headers:     []string{"X-Token"},
			Credential:  &Credential{Method: MethodSecret, Secret: "env/KEY"},
			Inspect:     true,
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("service = %+v, want %+v", got, want)
		}
	})

	t.Run("a definition replaces the built-in of the same name", func(t *testing.T) {
		resolved, _ := mustResolve(t, t.TempDir(), "egress:\n  default:\n    services:\n      github: { hosts: [ghe.example] }\n")
		got := resolved.Egress["default"].Services["github"]
		if !reflect.DeepEqual(got.Hosts, []string{"ghe.example"}) || got.Placeholder != "" {
			t.Errorf("github = %+v", got)
		}
	})

	cases := []struct{ name, body, want string }{
		{"no hosts", "{ inspect: true }", "needs hosts"},
		{"mid-host wildcard", "{ hosts: ['a.*.example.com'] }", "invalid host"},
		{"wildcard without a domain", "{ hosts: ['*..'] }", "invalid host"},
		{"wildcard host with a header placeholder", "{ hosts: ['*.example.com'], placeholder: VAR_1, headers: [H], credential: env/KEY }", `a secret binds to exact hosts, "*.example.com" is a wildcard`},
		{"star host with a header placeholder", "{ hosts: [a.com, '*'], placeholder: VAR_2, headers: [H], credential: env/KEY }", `"*" is a wildcard`},
		{"wildcard host with placeholder", "{ hosts: ['*.Example.COM.'], placeholder: PW, fields: [password], credential: env/KEY }", `"*.example.com" is a wildcard`},
		{"host with scheme", "{ hosts: ['https://example.com'] }", "invalid host"},
		{"secret without placeholder", "{ hosts: [a.com], credential: env/KEY }", "no placeholder"},
		{"bad secret", "{ hosts: [a.com], placeholder: VAR_3, headers: [H], credential: ghost/NOPE }", `unknown vault "ghost"`},
		{"placeholder without any secret", "{ hosts: [a.com], placeholder: VAR_4, headers: [H] }", "no secret to stand for"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantProblems(t, t.TempDir(), "egress:\n  default:\n    services:\n      svc: "+c.body+"\n", c.want)
		})
	}
}

func TestEgressAllowEntries(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), "egress:\n  default:\n    allow: [a.com, '*.b.com', a.com, '*']\n")
	if want := []string{"a.com", "*.b.com", "*"}; !reflect.DeepEqual(resolved.Egress["default"].Allow, want) {
		t.Errorf("allow = %v, want deduplicated %v", resolved.Egress["default"].Allow, want)
	}
	wantProblems(t, t.TempDir(), "egress:\n  default:\n    allow: ['http://a.com', 'ok.com']\n", `invalid allow entry "http://a.com"`)
}

func TestEgressExtend(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), `
egress:
  base:
    allow: [pypi.org]
    services:
      anthropic: env/KEY
  child:
    extends: base
    allow: [npmjs.org, pypi.org]
    services:
      github: env/OTHER
  rebind:
    extends: base
    services:
      anthropic: env/OTHER
`)
	child := resolved.Egress["child"]
	if want := []string{"pypi.org", "npmjs.org"}; !reflect.DeepEqual(child.Allow, want) {
		t.Errorf("child allow = %v, want %v", child.Allow, want)
	}
	if child.Services["anthropic"].SecretRef() != "env/KEY" || child.Services["github"].SecretRef() != "env/OTHER" {
		t.Errorf("child services = %+v", child.Services)
	}
	if _, leaked := resolved.Egress["base"].Services["github"]; leaked {
		t.Error("the child's service leaked into its parent")
	}
	if resolved.Egress["rebind"].Services["anthropic"].SecretRef() != "env/OTHER" {
		t.Error("a child could not rebind an inherited service's secret")
	}
	if resolved.Egress["base"].Services["anthropic"].SecretRef() != "env/KEY" {
		t.Error("rebinding in a child changed the parent")
	}
}

func TestEgressExtendDefault(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), "egress:\n  default: { allow: [a.com] }\n  tight: { extends: default, allow: [b.com] }\n")
	if want := []string{"a.com", "b.com"}; !reflect.DeepEqual(resolved.Egress["tight"].Allow, want) {
		t.Errorf("allow = %v, want %v", resolved.Egress["tight"].Allow, want)
	}
	// There is no implicit default to extend: extends: names a profile of the file.
	if _, err := Parse([]byte("egress:\n  tight: { extends: default, allow: [b.com] }\n")); err == nil || !strings.Contains(err.Error(), `extends "default", which is not an egress profile`) {
		t.Errorf("extends of an undefined default: %v", err)
	}
}

func TestEgressExtendErrors(t *testing.T) {
	for document, want := range map[string]string{
		"egress:\n  a: { extends: ghost }\n":                                       `egzo.yaml:2:17: egress.a: extends "ghost", which is not an egress profile`,
		"egress:\n  a: { extends: b }\n  b: { extends: c }\n  c: { extends: a }\n": "extends makes a cycle: a -> b -> c -> a",
		"egress:\n  a: { extends: a }\n":                                           "a -> a",
		"egress:\n  a: { extends: b }\n  b: { extends: a }\n":                      "a -> b -> a",
	} {
		if _, err := Parse([]byte(document)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) = %v, want %q", document, err, want)
		}
	}
}

func TestEgressConflictingCredentialsOnOneHost(t *testing.T) {
	wantProblems(t, t.TempDir(), `
egress:
  default:
    services:
      one: { hosts: [api.example.com], placeholder: VAR_5, headers: [A], credential: env/KEY }
      two: { hosts: [api.example.com], placeholder: VAR_6, headers: [B], credential: env/KEY }
`, `both cover host "api.example.com" with different credentials`)
	// Different hosts are not.
	mustResolve(t, t.TempDir(), `
egress:
  default:
    services:
      one: { hosts: [a.example.com], placeholder: VAR_11, headers: [A], credential: env/KEY }
      two: { hosts: [b.example.com], placeholder: VAR_12, headers: [B], credential: env/OTHER }
`)
}

func TestSameSwap(t *testing.T) {
	secret := func(ref string) *Credential { return &Credential{Method: MethodSecret, Secret: ref} }
	cases := []struct {
		name string
		a, b *ResolvedService
		want bool
	}{
		{"both plain", &ResolvedService{}, &ResolvedService{}, true},
		{"one plain", &ResolvedService{}, &ResolvedService{Placeholder: "A", Headers: []string{"H"}, Credential: secret("v/s")}, false},
		{"same everything", &ResolvedService{Placeholder: "A", Headers: []string{"H"}, Credential: secret("v/s")}, &ResolvedService{Placeholder: "A", Headers: []string{"H"}, Credential: secret("v/s")}, true},
		{"different header", &ResolvedService{Placeholder: "A", Headers: []string{"H"}}, &ResolvedService{Placeholder: "A", Headers: []string{"G"}}, false},
		{"different secret", &ResolvedService{Placeholder: "A", Credential: secret("v/1")}, &ResolvedService{Placeholder: "A", Credential: secret("v/2")}, false},
	}
	for _, c := range cases {
		if got := sameSwap(c.a, c.b); got != c.want {
			t.Errorf("%s: sameSwap = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestProfileReaches(t *testing.T) {
	profile := &ResolvedProfile{
		Allow:    []string{"*.pypi.org", "exact.example"},
		Services: map[string]*ResolvedService{"svc": {Hosts: []string{"service.example"}}},
	}
	for host, want := range map[string]bool{
		"files.pypi.org":  true,
		"pypi.org":        false,
		"exact.example":   true,
		"service.example": true,
		"other.example":   false,
	} {
		if got := profile.reaches(host); got != want {
			t.Errorf("reaches(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestBuiltinsAreSortedAndComplete(t *testing.T) {
	if got, want := builtinNames(), []string{"anthropic", "anthropic-oauth", "chatgpt", "claude", "github", "openai", "opencode"}; !reflect.DeepEqual(got, want) {
		t.Errorf("builtinNames = %v, want %v", got, want)
	}
	if got, want := HarnessNames(), []string{"claude-code", "codex", "custom", "opencode", "pi"}; !reflect.DeepEqual(got, want) {
		t.Errorf("HarnessNames = %v, want %v", got, want)
	}
	if _, ok := builtinService("nope"); ok {
		t.Error("builtinService found a service that does not exist")
	}
}

func TestTheAnthropicOAuthServiceIsBuiltInAndSendsABearerToken(t *testing.T) {
	service, ok := builtinService("anthropic-oauth")
	if !ok || service.Hosts[0] != "api.anthropic.com" || service.Placeholder != "CLAUDE_CODE_OAUTH_TOKEN" || !reflect.DeepEqual(service.Headers, []string{"Authorization"}) {
		t.Errorf("service = %+v, ok = %v", service, ok)
	}
}

// Claude Code sends a claude.ai sign-in's token to the MCP proxy too, for the account's connectors.
func TestTheClaudeServiceCoversTheConnectorProxy(t *testing.T) {
	service, ok := builtinService("claude")
	if !ok || !reflect.DeepEqual(service.Hosts, []string{"api.anthropic.com", "mcp-proxy.anthropic.com"}) {
		t.Errorf("service = %+v, ok = %v", service, ok)
	}
}

func TestPlaceholderServices(t *testing.T) {
	const login = `hosts: [app.example.com], credential: env/KEY, placeholder: SITE_PASSWORD, fields: [password]`

	t.Run("a placeholder service resolves and prints the variable", func(t *testing.T) {
		resolved, _ := mustResolve(t, t.TempDir(), "egress:\n  default:\n    services:\n      login: { "+login+" }\n")
		service := resolved.Egress["default"].Services["login"]
		if service.Placeholder != "SITE_PASSWORD" || service.SecretRef() != "env/KEY" || !reflect.DeepEqual(service.Fields, []string{"password"}) {
			t.Errorf("service = %+v", service)
		}
	})

	t.Run("headers say where the placeholder may go too", func(t *testing.T) {
		resolved, _ := mustResolve(t, t.TempDir(), "egress:\n  default:\n    services:\n      login: { hosts: [a.com], credential: env/KEY, placeholder: PW, headers: [X-Api-Key] }\n")
		if service := resolved.Egress["default"].Services["login"]; !reflect.DeepEqual(service.Headers, []string{"X-Api-Key"}) || service.Fields != nil {
			t.Errorf("service = %+v", service)
		}
	})

	t.Run("a child string keeps the placeholder", func(t *testing.T) {
		resolved, _ := mustResolve(t, t.TempDir(), `
egress:
  base: { services: { login: { `+login+` } } }
  child: { extends: base, services: { login: { credential: env/OTHER } } }
`)
		service := resolved.Egress["child"].Services["login"]
		if service.Placeholder != "SITE_PASSWORD" || service.SecretRef() != "env/OTHER" {
			t.Errorf("service = %+v", service)
		}
	})

	cases := []struct{ name, service, want string }{
		{"no secret", "{ hosts: [a.com], placeholder: SITE_PASSWORD, fields: [password] }", `"login" has a placeholder but no secret`},
		{"nowhere to go", "{ hosts: [a.com], credential: env/KEY, placeholder: SITE_PASSWORD }", `service "login" has a placeholder but no fields or headers`},
		{"empty fields", "{ hosts: [a.com], credential: env/KEY, placeholder: SITE_PASSWORD, fields: [] }", `no fields or headers`},
		{"empty field name", "{ hosts: [a.com], credential: env/KEY, placeholder: SITE_PASSWORD, fields: [''] }", `field "" is empty`},
		{"bad header name", "{ hosts: [a.com], credential: env/KEY, placeholder: SITE_PASSWORD, headers: ['X Key'] }", `header "X Key" is not a header name`},
		{"fields without a placeholder", "{ hosts: [a.com], fields: [password] }", `say where a placeholder goes`},
		{"headers without a placeholder", "{ hosts: [a.com], headers: [X-Key] }", `say where a placeholder goes`},
		{"secret without a placeholder", "{ hosts: [a.com], credential: env/KEY }", `service "login" has a secret but no placeholder`},
		{"dash in the name", "{ hosts: [a.com], credential: env/KEY, placeholder: MY-PASSWORD, fields: [p] }", `"MY-PASSWORD"`},
		{"leading digit", "{ hosts: [a.com], credential: env/KEY, placeholder: 1PASSWORD, fields: [p] }", `"1PASSWORD"`},
		{"set by egzo", "{ hosts: [a.com], credential: env/KEY, placeholder: HTTPS_PROXY, fields: [p] }", `"HTTPS_PROXY"`},
		{"egzo prefix", "{ hosts: [a.com], credential: env/KEY, placeholder: EGZO_TOKEN, fields: [p] }", `"EGZO_TOKEN"`},
		{"home", "{ hosts: [a.com], credential: env/KEY, placeholder: HOME, fields: [p] }", `"HOME"`},
		{"git helper without a placeholder", "{ hosts: [a.com], git_credential_helper: { username: u } }", `say where a placeholder goes`},
		{"git helper without Authorization", "{ hosts: [a.com], credential: env/KEY, placeholder: T, headers: [X-Key], git_credential_helper: { username: u } }",
			`git sends the credential in the Authorization header`},
		{"git helper without a username", "{ hosts: [a.com], credential: env/KEY, placeholder: T, headers: [Authorization], git_credential_helper: {} }", `username ""`},
		{"git helper username a shell could run", "{ hosts: [a.com], credential: env/KEY, placeholder: T, headers: [Authorization], git_credential_helper: { username: 'u;id' } }",
			`username "u;id"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantProblems(t, t.TempDir(), "egress:\n  default:\n    services:\n      login: "+c.service+"\n", c.want)
		})
	}

	t.Run("two services cannot share a variable", func(t *testing.T) {
		wantProblems(t, t.TempDir(), `
egress:
  default:
    services:
      login: { `+login+` }
      other: { hosts: [b.example.com], credential: env/OTHER, placeholder: SITE_PASSWORD, fields: [password] }
`, "SITE_PASSWORD")
	})

	t.Run("an agent cannot set a placeholder variable", func(t *testing.T) {
		wantProblems(t, t.TempDir(), `
egress:
  default:
    services:
      login: { `+login+` }
agents:
  coder: { harness: custom, image: x, env: { SITE_PASSWORD: hunter2 } }
`, "SITE_PASSWORD")
	})

	t.Run("there is no rule by method, and no singular path", func(t *testing.T) {
		for _, key := range []string{"path", "method", "methods"} {
			if _, err := Parse([]byte("egress:\n  default:\n    services:\n      login: { " + login + ", " + key + ": [x] }\n")); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("%s: err = %v", key, err)
			}
		}
	})
}

func TestTheOpenCodeServiceIsBuiltInAndSwapsTheKeyInEveryHeaderItsModelsTake(t *testing.T) {
	service, ok := builtinService("opencode")
	if !ok || len(service.Hosts) != 1 || service.Hosts[0] != "opencode.ai" || service.Placeholder != "OPENCODE_API_KEY" || !reflect.DeepEqual(service.Headers, []string{"Authorization", "x-api-key", "x-goog-api-key"}) {
		t.Errorf("service = %+v, ok = %v", service, ok)
	}
	if want := []string{"/inference/", "/zen/", "/console/api/v2/config", "/console/api/websearch"}; !reflect.DeepEqual(service.Paths, want) {
		t.Errorf("paths = %v, want %v", service.Paths, want)
	}
}

func TestTheBuiltInGitHubServiceIsACustomServiceWrittenOut(t *testing.T) {
	builtin, _ := mustResolve(t, t.TempDir(), "egress:\n  default:\n    services:\n      github: env/GITHUB_TOKEN\n")
	custom, _ := mustResolve(t, t.TempDir(), `
egress:
  default:
    services:
      github:
        hosts: [github.com, api.github.com]
        credential: env/GITHUB_TOKEN
        placeholder: GH_TOKEN
        headers: [Authorization]
        git_credential_helper: { username: x-access-token }
`)
	if got, want := *custom.Egress["default"].Services["github"], *builtin.Egress["default"].Services["github"]; !reflect.DeepEqual(got, want) {
		t.Errorf("custom = %+v (helper %+v), built-in = %+v (helper %+v)", got, got.GitCredentialHelper, want, want.GitCredentialHelper)
	}
}
