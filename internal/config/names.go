// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/egzo-ai/egzo/internal/names"
)

// reservedAgents are names egzo gives to its own containers, networks, DNS aliases or directories.
var reservedAgents = map[string]bool{"control": true, "proxy": true, "prep": true, "link": true}

// CheckInstanceName reports why name cannot be the name of an instance, or nil. An instance is addressed
// by its name alone, so the name must be a plain identifier, must not be one of the project's templates
// and must not make a container, network or directory that egzo already uses for something else.
func CheckInstanceName(name string, templates []string) error {
	switch {
	case !names.Instance(name):
		return fmt.Errorf("invalid instance name %q: a name is %s", name, names.IdentifierRule)
	case reservedAgents[name]:
		return fmt.Errorf("invalid instance name %q: it is reserved for egzo's own use", name)
	case name == "control-1" || name == "proxy-1" || name == "link-1":
		return fmt.Errorf("invalid instance name %q: its container would take the name of a sidecar", name)
	case name == "egress":
		return fmt.Errorf("invalid instance name %q: its network would be the proxy's", name)
	case strings.HasSuffix(name, "-home"):
		return fmt.Errorf("invalid instance name %q: names ending in -home are reserved for the volumes of instances", name)
	}
	for _, template := range templates {
		if name == template {
			return fmt.Errorf("invalid instance name %q: it is the name of a template; an instance needs a name of its own", name)
		}
	}
	return nil
}

func checkNames(file *File, p *problems) {
	agents := make([]string, 0, len(file.Agents))
	for name := range file.Agents {
		agents = append(agents, name)
	}
	sort.Strings(agents)
	for _, name := range agents {
		switch {
		case reservedAgents[name]:
			p.addf("agent %q: %q is reserved for egzo's own use", name, name)
		case !names.Identifier(name):
			p.addf("agent %q: a name is %s", name, names.IdentifierRule)
		}
	}
	for _, name := range sortedWorkspaceNames(file) {
		if !names.Identifier(name) {
			p.addf("workspace %q: a name is %s", name, names.IdentifierRule)
		}
	}
	// The policy of an agent with a provider is named <egress profile>+<provider> (ProfileName): a profile must not have such a name.
	for _, name := range slices.Sorted(maps.Keys(file.Egress)) {
		if !names.Identifier(name) {
			p.addf("egress profile %q: a name is %s", name, names.IdentifierRule)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(file.Providers)) {
		if !names.Identifier(name) {
			p.addf("provider %q: a name is %s", name, names.IdentifierRule)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(file.Jobs)) {
		if !names.Identifier(name) {
			p.addf("job %q: a name is %s", name, names.IdentifierRule)
		}
	}
}

// validBranch follows git's own rules for a ref name (git check-ref-format) and refuses a leading '-',
// which git would read as an option.
func validBranch(branch string) bool {
	if branch == "" || branch == "@" || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "/") ||
		strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") || strings.HasSuffix(branch, ".lock") ||
		strings.Contains(branch, "..") || strings.Contains(branch, "@{") || strings.Contains(branch, "//") {
		return false
	}
	for _, r := range branch {
		if r <= ' ' || r == 0x7f || strings.ContainsRune("~^:?*[\\", r) {
			return false
		}
	}
	for _, part := range strings.Split(branch, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// gitURLProblem reports why raw cannot be a git workspace's URL, or "".
func gitURLProblem(raw string) string {
	if !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return fmt.Sprintf("git url %q must be an https URL; ssh URLs and local paths are not supported", redact(raw))
	}
	parsed, err := url.Parse(raw)
	switch {
	case err != nil || parsed.Host == "":
		return "git url is not a valid URL"
	case parsed.User != nil:
		return "the git url must not contain credentials: bind a token to the github service of an egress profile instead"
	}
	return ""
}

// CheckGitURL reports why raw cannot be a git workspace's URL, or "".
func CheckGitURL(raw string) string { return gitURLProblem(raw) }

// checkGit validates a git source: https only, no credentials in the URL, a real branch name, a known layout.
func checkGit(name string, git *Git, p *problems) {
	if problem := gitURLProblem(git.URL); problem != "" {
		p.addf("workspace %q: %s", name, problem)
	}
	if git.Branch != "" && !validBranch(git.Branch) {
		p.addf("workspace %q: %q is not a valid git branch name", name, git.Branch)
	}
	if git.Layout != "" && git.Layout != LayoutWorktree && git.Layout != LayoutClone {
		p.addf("workspace %q: git layout %q is not one of worktree, clone", name, git.Layout)
	}
}

// redact hides userinfo so an error message never repeats a credential.
func redact(raw string) string {
	if parsed, err := url.Parse(raw); err == nil && parsed.User != nil {
		parsed.User = nil
		return parsed.String()
	}
	return raw
}

// reservedEnv are the variables egzo sets to wire an agent to its sidecars: replacing one would
// silently cut the agent off from its proxy or trust store, or point it at something else.
var reservedEnv = map[string]bool{
	"HTTPS_PROXY": true, "HTTP_PROXY": true, "NO_PROXY": true, "SSL_CERT_FILE": true, "REQUESTS_CA_BUNDLE": true,
	"CURL_CA_BUNDLE": true, "GIT_SSL_CAINFO": true, "NODE_EXTRA_CA_CERTS": true,
}

// envName is a usable environment variable name.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// placeholderReserved reports the variables a placeholder cannot take: those egzo sets in an agent
// (the proxy and trust store wiring, EGZO_*, the home, and what a harness sets).
func placeholderReserved(key string) bool {
	switch key {
	case "HOME", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN", "CLAUDE_CODE_OAUTH_SCOPES", "IS_SANDBOX":
		return true
	}
	return reservedEnvName(key)
}

func reservedEnvName(key string) bool {
	return strings.HasPrefix(key, "EGZO_") || reservedEnv[strings.ToUpper(key)]
}
