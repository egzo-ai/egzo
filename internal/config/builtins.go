// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"slices"
	"sort"
)

// builtinServices ship with egzo as data. A model provider is not one: it is an entry of providers: (providerTypes). A profile can bind a secret to one by name, or replace
// it entirely with its own definition of the same name. Each gives the agent its stand-in in the variable its
// clients read the key from, and the proxy swaps it in the header those clients send it in.
var builtinServices = map[string]ResolvedService{
	// gh sends GH_TOKEN as `Authorization: token ...`; git over HTTPS sends it as the password of a Basic credential, from
	// git's credential helper, which answers x-access-token (GitHub's user name for a token). GitHub takes the token either way.
	"github": {
		Hosts:               []string{"github.com", "api.github.com"},
		Placeholder:         "GH_TOKEN",
		Headers:             []string{"Authorization"},
		GitCredentialHelper: &GitCredentialHelper{Username: "x-access-token"},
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
