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
	if want := (&Inject{Header: "x-api-key"}); *anthropic.Inject != *want {
		t.Errorf("anthropic inject = %+v", anthropic.Inject)
	}
	github := services["github"]
	if *github.Inject != (Inject{Header: "Authorization", BasicUser: "x-access-token"}) || github.SecretRef() != "env/OTHER" {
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
	copied.Inject.Header = "evil"
	if builtinServices["anthropic"].Hosts[0] != "api.anthropic.com" || builtinServices["anthropic"].Inject.Header != "x-api-key" {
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
	t.Run("definition with injection", func(t *testing.T) {
		resolved, _ := mustResolve(t, t.TempDir(), `
egress:
  default:
    services:
      internal:
        hosts: [api.internal.example]
        inject: { header: X-Token, value: "tok {secret}" }
        credential: env/KEY
        inspect: true
`)
		got := resolved.Egress["default"].Services["internal"]
		want := &ResolvedService{
			Hosts:      []string{"api.internal.example"},
			Inject:     &Inject{Header: "X-Token", Value: "tok {secret}"},
			Credential: &Credential{Method: MethodSecret, Secret: "env/KEY"},
			Inspect:    true,
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("service = %+v, want %+v", got, want)
		}
	})

	t.Run("a definition replaces the built-in of the same name", func(t *testing.T) {
		resolved, _ := mustResolve(t, t.TempDir(), "egress:\n  default:\n    services:\n      github: { hosts: [ghe.example] }\n")
		got := resolved.Egress["default"].Services["github"]
		if !reflect.DeepEqual(got.Hosts, []string{"ghe.example"}) || got.Inject != nil {
			t.Errorf("github = %+v", got)
		}
	})

	cases := []struct{ name, body, want string }{
		{"no hosts", "{ inspect: true }", "needs hosts"},
		{"mid-host wildcard", "{ hosts: ['a.*.example.com'] }", "invalid host"},
		{"wildcard without a domain", "{ hosts: ['*..'] }", "invalid host"},
		{"wildcard host with inject", "{ hosts: ['*.example.com'], inject: { header: H }, credential: env/KEY }", `a secret binds to exact hosts, "*.example.com" is a wildcard`},
		{"star host with inject", "{ hosts: [a.com, '*'], inject: { header: H }, credential: env/KEY }", `"*" is a wildcard`},
		{"wildcard host with placeholder", "{ hosts: ['*.Example.COM.'], placeholder: PW, fields: [password], credential: env/KEY }", `"*.example.com" is a wildcard`},
		{"host with scheme", "{ hosts: ['https://example.com'] }", "invalid host"},
		{"inject without header", "{ hosts: [a.com], inject: {}, credential: env/KEY }", "inject needs a header"},
		{"secret without inject", "{ hosts: [a.com], credential: env/KEY }", "neither inject nor placeholder"},
		{"bad secret", "{ hosts: [a.com], inject: { header: H }, credential: ghost/NOPE }", `unknown vault "ghost"`},
		{"inject without any secret", "{ hosts: [a.com], inject: { header: H } }", "needs a secret"},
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
    extend: base
    allow: [npmjs.org, pypi.org]
    services:
      github: env/OTHER
  rebind:
    extend: base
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
	resolved, _ := mustResolve(t, t.TempDir(), "egress:\n  default: { allow: [a.com] }\n  tight: { extend: default, allow: [b.com] }\n")
	if want := []string{"a.com", "b.com"}; !reflect.DeepEqual(resolved.Egress["tight"].Allow, want) {
		t.Errorf("allow = %v, want %v", resolved.Egress["tight"].Allow, want)
	}
	// Extending an undefined default is fine: it is empty.
	mustResolve(t, t.TempDir(), "egress:\n  tight: { extend: default, allow: [b.com] }\n")
}

func TestEgressExtendErrors(t *testing.T) {
	wantProblems(t, t.TempDir(), "egress:\n  a: { extend: ghost }\n", `extends unknown profile "ghost"`)
	wantProblems(t, t.TempDir(), "egress:\n  a: { extend: b }\n  b: { extend: c }\n  c: { extend: a }\n", "extend cycle")
	wantProblems(t, t.TempDir(), "egress:\n  a: { extend: a }\n", "a -> a")
}

func TestEgressCycleReportNamesTheLoop(t *testing.T) {
	_, _, err := resolve(t, t.TempDir(), "egress:\n  a: { extend: b }\n  b: { extend: a }\n")
	if err == nil || !strings.Contains(err.Error(), "a -> b -> a") {
		t.Errorf("error = %v", err)
	}
}

func TestEgressConflictingInjectionOnOneHost(t *testing.T) {
	wantProblems(t, t.TempDir(), `
egress:
  default:
    services:
      one: { hosts: [api.example.com], inject: { header: A }, credential: env/KEY }
      two: { hosts: [api.example.com], inject: { header: B }, credential: env/KEY }
`, `both cover host "api.example.com" with different injection`)

	// The same injection on the same host is not a conflict.
	mustResolve(t, t.TempDir(), `
egress:
  default:
    services:
      one: { hosts: [api.example.com], inject: { header: A }, credential: env/KEY }
      two: { hosts: [api.example.com], inject: { header: A }, credential: env/KEY }
`)

	// With different paths it is: only one service would decide where the credential goes.
	wantProblems(t, t.TempDir(), `
egress:
  default:
    services:
      one: { hosts: [api.example.com], inject: { header: A }, credential: env/KEY, paths: [/api/] }
      two: { hosts: [api.example.com], inject: { header: A }, credential: env/KEY }
`, `services "one" and "two" put the same credential on host "api.example.com" with different paths`)
	// Nor are different hosts.
	mustResolve(t, t.TempDir(), `
egress:
  default:
    services:
      one: { hosts: [a.example.com], inject: { header: A }, credential: env/KEY }
      two: { hosts: [b.example.com], inject: { header: B }, credential: env/OTHER }
`)
}

func TestSameInjection(t *testing.T) {
	h := func(header string) *Inject { return &Inject{Header: header} }
	cases := []struct {
		name string
		a, b *ResolvedService
		want bool
	}{
		{"both plain", &ResolvedService{}, &ResolvedService{}, true},
		{"one plain", &ResolvedService{}, &ResolvedService{Inject: h("A")}, false},
		{"same header and secret", &ResolvedService{Inject: h("A"), Credential: &Credential{Method: MethodSecret, Secret: "v/s"}}, &ResolvedService{Inject: h("A"), Credential: &Credential{Method: MethodSecret, Secret: "v/s"}}, true},
		{"different header", &ResolvedService{Inject: h("A")}, &ResolvedService{Inject: h("B")}, false},
		{"different secret", &ResolvedService{Inject: h("A"), Credential: &Credential{Method: MethodSecret, Secret: "v/1"}}, &ResolvedService{Inject: h("A"), Credential: &Credential{Method: MethodSecret, Secret: "v/2"}}, false},
	}
	for _, c := range cases {
		if got := sameInjection(c.a, c.b); got != c.want {
			t.Errorf("%s: sameInjection = %v, want %v", c.name, got, c.want)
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
	if !ok || service.Hosts[0] != "api.anthropic.com" || service.Inject.Header != "Authorization" || service.Inject.Value != "Bearer {secret}" {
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
		if service.Placeholder != "SITE_PASSWORD" || service.SecretRef() != "env/KEY" || service.Inject != nil || !reflect.DeepEqual(service.Fields, []string{"password"}) {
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
  child: { extend: base, services: { login: env/OTHER } }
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
		{"fields without a placeholder", "{ hosts: [a.com], credential: env/KEY, inject: { header: X }, fields: [password] }", `fields and headers say where a placeholder goes`},
		{"headers without a placeholder", "{ hosts: [a.com], headers: [X-Key] }", `fields and headers say where a placeholder goes`},
		{"inject and placeholder", "{ " + login + ", inject: { header: X } }", "both inject and placeholder"},
		{"secret with neither", "{ hosts: [a.com], credential: env/KEY }", `service "login" has a secret but neither inject nor placeholder`},
		{"dash in the name", "{ hosts: [a.com], credential: env/KEY, placeholder: MY-PASSWORD, fields: [p] }", `"MY-PASSWORD"`},
		{"leading digit", "{ hosts: [a.com], credential: env/KEY, placeholder: 1PASSWORD, fields: [p] }", `"1PASSWORD"`},
		{"set by egzo", "{ hosts: [a.com], credential: env/KEY, placeholder: HTTPS_PROXY, fields: [p] }", `"HTTPS_PROXY"`},
		{"egzo prefix", "{ hosts: [a.com], credential: env/KEY, placeholder: EGZO_TOKEN, fields: [p] }", `"EGZO_TOKEN"`},
		{"home", "{ hosts: [a.com], credential: env/KEY, placeholder: HOME, fields: [p] }", `"HOME"`},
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

func TestTheOpenCodeServiceIsBuiltInAndSendsABearerTokenToOpenCodeAi(t *testing.T) {
	service, ok := builtinService("opencode")
	if !ok || len(service.Hosts) != 1 || service.Hosts[0] != "opencode.ai" || service.Inject.Header != "Authorization" || service.Inject.Value != "Bearer {secret}" {
		t.Errorf("service = %+v, ok = %v", service, ok)
	}
	if want := []string{"/inference/", "/zen/", "/console/api/v2/config", "/console/api/websearch"}; !reflect.DeepEqual(service.Paths, want) {
		t.Errorf("paths = %v, want %v", service.Paths, want)
	}
}
