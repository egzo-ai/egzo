// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"slices"
	"sort"
)

// builtinServices ship with egzo as data. A profile can bind a secret to one by name, or replace
// it entirely with its own definition of the same name. Each gives the agent its stand-in in the variable its
// clients read the key from, and the proxy swaps it in the header those clients send it in.
var builtinServices = map[string]ResolvedService{
	"anthropic": {
		Hosts:       []string{"api.anthropic.com"},
		Placeholder: "ANTHROPIC_API_KEY",
		Headers:     []string{"x-api-key"},
	},
	// A Claude subscription token (`claude setup-token`, sk-ant-oat...) is not an API key: the API takes it
	// as a bearer token. Bind it to this service, and an API key to "anthropic".
	"anthropic-oauth": {
		Hosts:       []string{"api.anthropic.com"},
		Placeholder: "CLAUDE_CODE_OAUTH_TOKEN",
		Headers:     []string{"Authorization"},
	},
	// The key of an OpenCode Go or Console workspace (a service account's) is for opencode.ai, which is
	// also the website and the Console. The paths are where OpenCode sends it (anomalyco/opencode, packages/core/src/plugin/
	// provider/opencode.ts): the model calls (Zen and Go under /inference/, /zen/ before them), and the Console's config
	// (the workspace's header for the model calls, its models and policies) and web search. Its model list, on
	// models.opencode.ai, takes none. OpenCode and pi send the key the way the model's own API takes one: a bearer token, x-api-key for
	// the models served as Anthropic's API (/inference/anthropic/: Claude, Qwen, MiniMax), x-goog-api-key for Gemini (/inference/google/).
	"opencode": {
		Hosts:       []string{"opencode.ai"},
		Paths:       []string{"/inference/", "/zen/", "/console/api/v2/config", "/console/api/websearch"},
		Placeholder: "OPENCODE_API_KEY",
		Headers:     []string{"Authorization", "x-api-key", "x-goog-api-key"},
	},
	// gh sends GH_TOKEN as `Authorization: token ...`; git over HTTPS sends it as the password of a Basic credential, from
	// git's credential helper, which answers x-access-token (GitHub's user name for a token). GitHub takes the token either way.
	"github": {
		Hosts:               []string{"github.com", "api.github.com"},
		Placeholder:         "GH_TOKEN",
		Headers:             []string{"Authorization"},
		GitCredentialHelper: &GitCredentialHelper{Username: "x-access-token"},
	},
	// An OpenAI API key, sent as a bearer token (platform.openai.com/docs/api-reference/authentication). Codex reads it from
	// its auth.json, which egzo writes with the stand-in.
	"openai": {
		Hosts:       []string{"api.openai.com"},
		Placeholder: "OPENAI_API_KEY",
		Headers:     []string{"Authorization"},
	},
	// A Claude subscription (Pro, Max, Team, Enterprise), signed in from Claude Code's own /login (its token URL in
	// @anthropic-ai/claude-code 2.1.310). Claude Code sends the token to api.anthropic.com, for the model and its account, and
	// to mcp-proxy.anthropic.com, for the connectors of the claude.ai account (/v1/mcp/{server_id}, in 2.1.314);
	// its logout forgets the tokens locally, so there is no revoke URL.
	"claude": {
		Hosts: []string{"api.anthropic.com", "mcp-proxy.anthropic.com"},
		Credential: &Credential{
			Method:   MethodOAuth,
			TokenURL: "https://platform.claude.com/v1/oauth/token",
		},
	},
	// A ChatGPT Plus or Pro sign-in, as Codex makes it (openai/codex, login/src/auth/manager.rs and revoke.rs). chatgpt.com
	// is also ChatGPT's website: Codex's calls go under /backend-api/ (the model, usage, apps), and nothing else gets the token.
	"chatgpt": {
		Hosts: []string{"chatgpt.com"},
		Paths: []string{"/backend-api/"},
		Credential: &Credential{
			Method:    MethodOAuth,
			TokenURL:  "https://auth.openai.com/oauth/token",
			RevokeURL: "https://auth.openai.com/oauth/revoke",
		},
	},
}

func builtinService(name string) (*ResolvedService, bool) {
	service, ok := builtinServices[name]
	if !ok {
		return nil, false
	}
	copied := service
	copied.Hosts = append([]string(nil), service.Hosts...)
	copied.Paths = slices.Clone(service.Paths)
	copied.Headers = slices.Clone(service.Headers)
	if service.GitCredentialHelper != nil {
		helper := *service.GitCredentialHelper
		copied.GitCredentialHelper = &helper
	}
	if service.Credential != nil {
		credential := *service.Credential
		copied.Credential = &credential
	}
	return &copied, true
}

func builtinNames() []string {
	names := make([]string, 0, len(builtinServices))
	for name := range builtinServices {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// harnesses lists the supported harnesses and the provider hosts each one needs to reach.
var harnesses = map[string][]string{
	"claude-code": {"api.anthropic.com"},
	"opencode":    {"models.opencode.ai"},
	"codex":       nil, // chatgpt.com for a ChatGPT sign-in or api.openai.com for an API key: see codexReach
	"pi":          nil,
	"custom":      nil,
}

// HarnessNames lists the supported harnesses, sorted.
func HarnessNames() []string {
	names := make([]string, 0, len(harnesses))
	for name := range harnesses {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
