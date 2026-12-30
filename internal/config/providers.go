// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Provider is one account at one model provider (#148), under a name of the user's own. Type is the provider's id in OpenCode and models.dev,
// and says where its key goes; without one the entry says it itself, with Hosts, Env and Headers.
type Provider struct {
	Type string `yaml:"type,omitempty"`
	// Hosts and Paths are where the key may go, Env the variable an agent reads its stand-in from, Headers where the proxy swaps it.
	Hosts      []string    `yaml:"hosts,omitempty"`
	Paths      []string    `yaml:"paths,omitempty"`
	Env        string      `yaml:"env,omitempty"`
	Headers    []string    `yaml:"headers,omitempty"`
	Credential *Credential `yaml:"credential,omitempty"`
}

// ProviderName is the provider an agent uses. It is one, whatever the harness could hold.
type ProviderName string

func (n *ProviderName) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return fmt.Errorf("line %d: provider names one provider of the file's providers: a second one is for a second agent template", node.Line)
	}
	*n = ProviderName(node.Value)
	return nil
}

// ResolvedProvider is a provider with what its type says.
type ResolvedProvider struct {
	Type       string      `yaml:"type,omitempty"`
	Hosts      []string    `yaml:"hosts"`
	Paths      []string    `yaml:"paths,omitempty"`
	Credential *Credential `yaml:"credential"`
	Env        string      `yaml:"env,omitempty"`
	// EnvByHarness is the variable of a harness that does not read Env.
	EnvByHarness map[string]string `yaml:"env_by_harness,omitempty"`
	Headers      []string          `yaml:"headers,omitempty"`
}

// MethodSetupToken is a provider's credential method: the token of `claude setup-token`, a secret the API takes as a bearer token.
const MethodSetupToken = "setup-token"

// The harnesses with something of their own here.
const (
	harnessClaude   = "claude-code"
	harnessCodex    = "codex"
	harnessOpenCode = "opencode"
	harnessPi       = "pi"
	harnessCustom   = "custom"
)

// providerType is what egzo knows of a provider: a hand-written table, as it decides where a key may go. The variables and headers were
// recorded from OpenCode 2.6.7 and pi 1.12.0; models.dev is a reference for them, not a source.
// internal/config/PROVIDERS.md is how it is kept current.
type providerType struct {
	ResolvedProvider
	// methods are the credentials it takes beside a secret, each with what is different about it. A harness makes a sign-in itself, so
	// each is for the one that does.
	methods map[string]providerMethod
	// pi is pi's own id of the provider where it is not the type; "-" where pi does not have it.
	pi string
	// opencode is where Claude Code and Codex find the provider's models, for the ones that serve both: the base URL without the API's name.
	opencode string
}

type providerMethod struct {
	ResolvedProvider
	harness string
}

var (
	bearerHeader = []string{"Authorization"}
	anyKeyHeader = []string{"Authorization", "x-api-key", "x-goog-api-key"} // each model's API takes its own
	// consolePaths are the OpenCode Console's: the workspace's config and web search.
	consolePaths = []string{"/console/api/v2/config", "/console/api/websearch"}
)

func keyAt(host, env string, headers ...string) ResolvedProvider {
	if headers == nil {
		headers = bearerHeader
	}
	return ResolvedProvider{Hosts: []string{host}, Env: env, Headers: headers}
}

func keyUnder(host string, paths []string, env string, headers ...string) ResolvedProvider {
	p := keyAt(host, env, headers...)
	p.Paths = paths
	return p
}

var providerTypes = map[string]providerType{
	"anthropic": {
		ResolvedProvider: keyAt("api.anthropic.com", "ANTHROPIC_API_KEY", "x-api-key"),
		methods: map[string]providerMethod{
			// A Claude subscription (Pro, Max, Team, Enterprise), signed in from Claude Code's own /login (its token URL in
			// @anthropic-ai/claude-code 2.1.310). Claude Code sends the token to api.anthropic.com, for the model and its account, and to
			// mcp-proxy.anthropic.com, for the connectors of the claude.ai account (/v1/mcp/{server_id}, in 2.1.314); its logout forgets
			// the tokens locally, so there is no revoke URL.
			MethodOAuth: {harness: harnessClaude, ResolvedProvider: ResolvedProvider{
				Hosts:      []string{"api.anthropic.com", "mcp-proxy.anthropic.com"},
				Credential: &Credential{Method: MethodOAuth, TokenURL: "https://platform.claude.com/v1/oauth/token"},
			}},
			// A subscription token (`claude setup-token`, sk-ant-oat...) is not an API key: the API takes it as a bearer token.
			MethodSetupToken: {harness: harnessClaude, ResolvedProvider: keyAt("api.anthropic.com", "CLAUDE_CODE_OAUTH_TOKEN")},
		},
	},
	"openai": {
		ResolvedProvider: keyAt("api.openai.com", "OPENAI_API_KEY"),
		methods: map[string]providerMethod{
			// A ChatGPT Plus or Pro sign-in, as Codex makes it (openai/codex, login/src/auth/manager.rs and revoke.rs). chatgpt.com is also
			// ChatGPT's website: Codex's calls go under /backend-api/ (the model, usage, apps), and nothing else gets the token.
			MethodOAuth: {harness: harnessCodex, ResolvedProvider: ResolvedProvider{
				Hosts: []string{"chatgpt.com"},
				Paths: []string{"/backend-api/"},
				Credential: &Credential{Method: MethodOAuth, TokenURL: "https://auth.openai.com/oauth/token",
					RevokeURL: "https://auth.openai.com/oauth/revoke"},
			}},
		},
	},
	// OpenCode's subscription and its pay-as-you-go take the same key, of a Console workspace, and the URL says which is billed: the paths
	// keep an agent on the one its template names. opencode.ai is also the website and the Console. The paths are where OpenCode sends the
	// key (anomalyco/opencode, packages/core/src/plugin/provider/opencode.ts): the model calls, Go's usage limits (/zen/go/), and the
	// Console's config (the workspace's header for the model calls, its models and policies) and web search.
	"opencode-go": {
		ResolvedProvider: keyUnder("opencode.ai", append([]string{"/inference/go/", "/zen/go/"}, consolePaths...), "OPENCODE_API_KEY", anyKeyHeader...),
		opencode:         "https://opencode.ai/inference/go",
	},
	"opencode": {
		ResolvedProvider: keyUnder("opencode.ai", append([]string{"/inference/", "/zen/"}, consolePaths...), "OPENCODE_API_KEY", anyKeyHeader...),
		opencode:         "https://opencode.ai/inference",
	},
	"openrouter":   {ResolvedProvider: keyAt("openrouter.ai", "OPENROUTER_API_KEY", "Authorization", "x-api-key")},
	"google":       {ResolvedProvider: keyAt("generativelanguage.googleapis.com", "GEMINI_API_KEY", "x-goog-api-key")},
	"xai":          {ResolvedProvider: keyAt("api.x.ai", "XAI_API_KEY")},
	"groq":         {ResolvedProvider: keyAt("api.groq.com", "GROQ_API_KEY")},
	"mistral":      {ResolvedProvider: keyAt("api.mistral.ai", "MISTRAL_API_KEY")},
	"deepseek":     {ResolvedProvider: keyAt("api.deepseek.com", "DEEPSEEK_API_KEY")},
	"cerebras":     {ResolvedProvider: keyAt("api.cerebras.ai", "CEREBRAS_API_KEY")},
	"togetherai":   {ResolvedProvider: keyAt("api.together.ai", "TOGETHER_API_KEY"), pi: "together"},
	"moonshotai":   {ResolvedProvider: keyAt("api.moonshot.ai", "MOONSHOT_API_KEY")},
	"fireworks-ai": {ResolvedProvider: keyAt("api.fireworks.ai", "FIREWORKS_API_KEY", "Authorization", "x-api-key"), pi: "fireworks"},
	// Z.AI's subscription and its pay-as-you-go are two URLs of one host. What pi calls zai is the subscription; it does not have the other.
	"zai-coding-plan": {
		ResolvedProvider: ResolvedProvider{Hosts: []string{"api.z.ai"}, Paths: []string{"/api/coding/paas/"}, Env: "ZHIPU_API_KEY",
			EnvByHarness: map[string]string{harnessPi: "ZAI_API_KEY"}, Headers: bearerHeader},
		pi: "zai",
	},
	"zai": {ResolvedProvider: keyUnder("api.z.ai", []string{"/api/paas/"}, "ZHIPU_API_KEY"), pi: "-"},
}

// ProviderTypes are the names of the types, sorted.
func ProviderTypes() []string { return slices.Sorted(maps.Keys(providerTypes)) }

// takes reports whether egzo can connect a harness to the type.
func (t providerType) takes(typeName, harness string) bool {
	switch harness {
	case harnessClaude:
		return typeName == "anthropic" || t.opencode != ""
	case harnessCodex:
		return typeName == "openai" || t.opencode != ""
	case harnessPi:
		return t.pi != "-"
	}
	return true
}

// clone is the provider with nothing shared with the table.
func (p ResolvedProvider) clone() *ResolvedProvider {
	p.Hosts, p.Paths, p.Headers, p.EnvByHarness = slices.Clone(p.Hosts), slices.Clone(p.Paths), slices.Clone(p.Headers), maps.Clone(p.EnvByHarness)
	if p.Credential != nil {
		credential := *p.Credential
		p.Credential = &credential
	}
	return &p
}

// service is the provider as a service of the profile of an agent of the harness: what the proxy enforces, and the variable that holds the
// agent's stand-in. Claude Code reads the key of a server that is not Anthropic's as a bearer token.
func (p *ResolvedProvider) service(harness string) *ResolvedService {
	s := &ResolvedService{Hosts: p.Hosts, Paths: p.Paths, Credential: p.Credential, Placeholder: p.Env, Headers: p.Headers}
	if variable := p.EnvByHarness[harness]; variable != "" {
		s.Placeholder = variable
	}
	if harness == harnessClaude && providerTypes[p.Type].opencode != "" {
		s.Placeholder = "ANTHROPIC_AUTH_TOKEN"
	}
	if s.Credential.Method == MethodSetupToken {
		s.Credential = &Credential{Method: MethodSecret, Secret: p.Credential.Secret}
	}
	return s
}

// Service is the provider as a service, whatever the harness: what a list of the project's credentials shows.
func (p *ResolvedProvider) Service() *ResolvedService { return p.service("") }

// resolveProviders checks the providers and declares the secrets they name.
func resolveProviders(file *File, egress map[string]*ResolvedProfile, secrets map[string]SecretRef, p *problems) map[string]*ResolvedProvider {
	if len(file.Providers) == 0 {
		return nil
	}
	resolved := map[string]*ResolvedProvider{}
	for _, name := range slices.Sorted(maps.Keys(file.Providers)) {
		for _, profile := range slices.Sorted(maps.Keys(egress)) {
			if egress[profile].Services[name] != nil {
				p.addf("provider %q: a service of egress profile %q has the same name: the proxy's records and `egzo proxy logout` could not tell them apart", name, profile)
			}
		}
		if provider := resolveProvider(file, name, file.Providers[name], secrets, p); provider != nil {
			resolved[name] = provider
		}
	}
	return resolved
}

// resolveProvider is one provider, or nil when something is wrong with it.
func resolveProvider(file *File, name string, provider Provider, secrets map[string]SecretRef, p *problems) *ResolvedProvider {
	if provider.Type == "" {
		return resolveOwnProvider(file, name, provider, secrets, p)
	}
	known, ok := providerTypes[provider.Type]
	if !ok {
		if close := suggest(provider.Type, ProviderTypes()); close != "" {
			p.addf("provider %q: unknown type %q (did you mean %q?)", name, provider.Type, close)
		} else {
			p.addf("provider %q: unknown type %q (types: %s); for another provider leave type out and give hosts, env and headers", name, provider.Type,
				strings.Join(ProviderTypes(), ", "))
		}
		return nil
	}
	valid := true
	for _, field := range []struct {
		name string
		set  bool
	}{{"hosts", provider.Hosts != nil}, {"paths", provider.Paths != nil}, {"env", provider.Env != ""}, {"headers", provider.Headers != nil}} {
		if field.set {
			p.addf("provider %q: %s comes with the type %q; leave type out to say where the key goes yourself", name, field.name, provider.Type)
			valid = false
		}
	}
	credential := providerCredential(name, provider.Credential, p)
	if credential == nil || !valid {
		return nil
	}
	if credential.Method != MethodSecret {
		method, takes := known.methods[credential.Method]
		if !takes {
			p.addf("provider %q: type %q has no method %q (methods: %s)", name, provider.Type, credential.Method,
				strings.Join(append([]string{MethodSecret}, slices.Sorted(maps.Keys(known.methods))...), ", "))
			return nil
		}
		known.ResolvedProvider = method.ResolvedProvider
	}
	if credential.TokenURL != "" || credential.RevokeURL != "" {
		p.addf("provider %q: the token_url and revoke_url come with the type %q", name, provider.Type)
		return nil
	}
	resolved := known.ResolvedProvider.clone()
	resolved.Type = provider.Type
	if credential.Method == MethodOAuth {
		if credential.Secret != "" {
			p.addf("provider %q: a sign-in (method oauth) reads no secret from a vault: the proxy captures its tokens", name)
			return nil
		}
		return resolved // with the type's token URLs
	}
	if !declareProviderSecret(file, name, credential, secrets, p) {
		return nil
	}
	resolved.Credential = credential
	return resolved
}

// resolveOwnProvider is a provider without a type: a server of the user's own, whose key goes where the entry says. It is checked as the
// service it is to the proxy.
func resolveOwnProvider(file *File, name string, provider Provider, secrets map[string]SecretRef, p *problems) *ResolvedProvider {
	if provider.Hosts == nil {
		p.addf("provider %q needs a type or hosts (types: %s)", name, strings.Join(ProviderTypes(), ", "))
		return nil
	}
	valid := true
	if provider.Env == "" {
		p.addf("provider %q needs env: the variable the agent's harness reads the key from", name)
		valid = false
	}
	if len(provider.Headers) == 0 {
		p.addf("provider %q needs headers: where the harness sends the key, such as [Authorization]", name)
		valid = false
	}
	if reason := placeholderProblem(provider.Env); provider.Env != "" && reason != "" {
		p.addf("provider %q: env %q %s", name, provider.Env, reason)
		valid = false
	}
	credential := providerCredential(name, provider.Credential, p)
	if credential == nil || !valid {
		return nil
	}
	if credential.Method != MethodSecret {
		p.addf("provider %q: without a type its credential is a secret, <vault>/<secret>: egzo does not know its sign-in", name)
		return nil
	}
	definition := ServiceDef{Hosts: provider.Hosts, Paths: provider.Paths, Placeholder: provider.Env, Headers: provider.Headers, Credential: credential}
	r := &egressResolver{file: file, problems: p, secrets: secrets}
	checked := r.checkDefinition(fmt.Sprintf("provider %q", name), definition)
	if checked == nil {
		return nil
	}
	return &ResolvedProvider{Hosts: checked.Hosts, Paths: checked.Paths, Env: checked.Placeholder, Headers: checked.Headers, Credential: checked.Credential}
}

// providerCredential is the credential of a provider with its method filled in, or nil when there is none.
func providerCredential(name string, credential *Credential, p *problems) *Credential {
	if credential == nil {
		p.addf("provider %q needs a credential: <vault>/<secret>, or a method such as { method: oauth }", name)
		return nil
	}
	copied := *credential
	copied.short = false
	if copied.Method == "" {
		copied.Method = MethodSecret
	}
	return &copied
}

func declareProviderSecret(file *File, name string, credential *Credential, secrets map[string]SecretRef, p *problems) bool {
	problem, ok := declareSecret(file, secrets, credential.Secret)
	if problem != "" {
		p.addf("provider %q: %s", name, problem)
	}
	return ok
}

// profileSeparator joins the names of an egress profile and a provider in ProfileName: no name can have it.
const profileSeparator = "+"

// ProfileName names the policy the proxy binds an instance of the agent to: its egress profile, and its provider when it has one.
func (a ResolvedAgent) ProfileName() string {
	if a.Provider == "" {
		return a.Egress
	}
	return a.Egress + profileSeparator + a.Provider
}

// ProfileOf is the policy of an agent: its egress profile with its provider in it, as one more service under the provider's name. Everything
// that asks what an agent may reach or holds asks this, not the egress profile alone.
func (r *Resolved) ProfileOf(agent ResolvedAgent) *ResolvedProfile {
	if whole := r.Egress[agent.ProfileName()]; whole != nil {
		return whole // it has no provider, or is a published template's, which is whole already
	}
	profile, provider := r.Egress[agent.Egress], r.Providers[agent.Provider]
	if profile == nil || provider == nil {
		return profile
	}
	whole := *profile
	whole.Services = maps.Clone(profile.Services)
	if whole.Services == nil {
		whole.Services = map[string]*ResolvedService{}
	}
	whole.Services[agent.Provider] = provider.service(agent.Harness)
	return &whole
}

// AgentProfiles are the policies the agents run under, by ProfileName.
func (r *Resolved) AgentProfiles() map[string]*ResolvedProfile {
	profiles := map[string]*ResolvedProfile{}
	for _, name := range slices.Sorted(maps.Keys(r.Agents)) {
		agent := r.Agents[name]
		if profile := r.ProfileOf(agent); profile != nil {
			profiles[agent.ProfileName()] = profile
		}
	}
	return profiles
}

// checkProvider checks an agent's provider against its harness and the rest of its template, and returns the agent with what its harness is
// given for it: the model under the name it knows it by, and the provider's address for one that does not have it.
func checkProvider(name string, agent Agent, profileName string, resolved *Resolved, file *File, p *problems) Agent {
	if agent.Provider == "" {
		return agent
	}
	providerName := string(agent.Provider)
	if _, ok := file.Providers[providerName]; !ok {
		names := slices.Sorted(maps.Keys(file.Providers))
		switch close := suggest(providerName, names); {
		case close != "":
			p.addf("agent %q: unknown provider %q (did you mean %q?)", name, providerName, close)
		case len(names) == 0:
			p.addf("agent %q: unknown provider %q: the file has no providers:", name, providerName)
		default:
			p.addf("agent %q: unknown provider %q (providers: %s)", name, providerName, strings.Join(names, ", "))
		}
		return agent
	}
	provider := resolved.Providers[providerName]
	if provider == nil {
		return agent // reported with the provider
	}
	service := provider.service(agent.Harness)
	checkProviderBesideProfile(name, agent, providerName, profileName, service, resolved.Egress[profileName], p)
	if provider.Type == "" {
		return agent
	}

	known := providerTypes[provider.Type]
	if !known.takes(provider.Type, agent.Harness) {
		var types []string
		for _, candidate := range ProviderTypes() {
			if providerTypes[candidate].takes(candidate, agent.Harness) {
				types = append(types, candidate)
			}
		}
		p.addf("agent %q: provider %q: %s cannot use type %q (types it can use: %s)", name, providerName, agent.Harness, provider.Type, strings.Join(types, ", "))
		return agent
	}
	if method, ok := known.methods[provider.Credential.Method]; ok && agent.Harness != method.harness && agent.Harness != harnessCustom {
		p.addf("agent %q: provider %q: its method %s works in %s only, not in %s: give %s an API key", name, providerName, provider.Credential.Method,
			method.harness, agent.Harness, agent.Harness)
		return agent
	}
	if agent.Harness == harnessCustom {
		return agent
	}
	if agent.Model == "" {
		if known.opencode != "" {
			p.addf("agent %q needs a model: provider %q is of type %q, which has no default (the harness would choose one of another provider)", name, providerName, provider.Type)
		}
		return agent
	}
	// openrouter has models of its own, named openrouter/...
	own, again := strings.CutPrefix(agent.Model, provider.Type+"/")
	if !again && agent.Harness == harnessPi && known.pi != "" {
		own, again = strings.CutPrefix(agent.Model, known.pi+"/")
	}
	if again && provider.Type != "openrouter" {
		p.addf("agent %q: model %q names its provider again: write %q, egzo gives the harness the rest", name, agent.Model, own)
		return agent
	}
	switch {
	case agent.Harness == harnessOpenCode:
		agent.Model = provider.Type + "/" + agent.Model
	case agent.Harness == harnessPi && known.pi != "":
		agent.Model = known.pi + "/" + agent.Model
	case agent.Harness == harnessPi:
		agent.Model = provider.Type + "/" + agent.Model
	case agent.Harness == harnessClaude && known.opencode != "":
		// what OpenCode's documentation has set by hand. Every tier is the template's model: Claude Code uses the small one by itself.
		env := map[string]string{"ANTHROPIC_BASE_URL": known.opencode + "/anthropic"}
		for _, tier := range []string{"FABLE", "OPUS", "SONNET", "HAIKU"} {
			env["ANTHROPIC_DEFAULT_"+tier+"_MODEL"] = agent.Model
		}
		maps.Copy(env, agent.Env) // the template's own win
		agent.Env = env
	case agent.Harness == harnessCodex && known.opencode != "":
		agent.Settings = mergeSettings(Settings{
			"model_provider": provider.Type,
			"model_providers": map[string]any{provider.Type: map[string]any{
				"name": provider.Type, "base_url": known.opencode + "/openai/v1", "env_key": service.Placeholder, "wire_api": "responses",
			}},
		}, agent.Settings)
	}
	return agent
}

// unaddressedProvider is a warning when a provider without a type is of no use to its agent: egzo does not know where such a server is, and
// Claude Code and Codex go to their own maker's when the template does not say.
func unaddressedProvider(name string, agent Agent, provider *ResolvedProvider) string {
	if provider == nil || provider.Type != "" {
		return ""
	}
	var host, missing string
	switch agent.Harness {
	case harnessClaude:
		settingsEnv, _ := agent.Settings["env"].(map[string]any)
		if agent.Env["ANTHROPIC_BASE_URL"] == "" && settingsEnv["ANTHROPIC_BASE_URL"] == nil {
			host, missing = "api.anthropic.com", "set ANTHROPIC_BASE_URL in its env"
		}
	case harnessCodex:
		if agent.Settings["model_provider"] == nil && agent.Settings["openai_base_url"] == nil {
			host, missing = "api.openai.com", "set model_provider and model_providers in its settings"
		}
	}
	if host == "" || slices.Contains(provider.Hosts, host) {
		return ""
	}
	return fmt.Sprintf("warning: agent %q: nothing tells %s where its provider %q is, so it calls %s: %s", name, agent.Harness, agent.Provider, host, missing)
}

// checkProviderBesideProfile refuses a provider that the agent's env or a service of its egress profile gets in the way of: one variable
// holds one stand-in, and one credential goes to a host.
func checkProviderBesideProfile(name string, agent Agent, provider, profileName string, service *ResolvedService, profile *ResolvedProfile, p *problems) {
	if _, set := agent.Env[service.Placeholder]; set && service.Placeholder != "" {
		p.addf("agent %q: env %s is also the variable of its provider %q", name, service.Placeholder, provider)
	}
	if profile == nil {
		return
	}
	for _, other := range sortedServices(profile) {
		beside := profile.Services[other]
		if service.Placeholder != "" && service.Placeholder == beside.Placeholder {
			p.addf("agent %q: provider %q and service %q of egress profile %q share the variable %s", name, provider, other, profileName, service.Placeholder)
		}
		for _, host := range service.Hosts {
			if slices.Contains(beside.Hosts, host) {
				p.addf("agent %q: provider %q and service %q of egress profile %q both cover host %q", name, provider, other, profileName, host)
			}
		}
		if service.OAuth() && beside.OAuth() && service.Credential.TokenURL == beside.Credential.TokenURL {
			p.addf("agent %q: provider %q and service %q of egress profile %q share the token URL %s", name, provider, other, profileName, service.Credential.TokenURL)
		}
	}
}

// mergeSettings is over with the keys of under it does not have, at every depth.
func mergeSettings(under, over map[string]any) map[string]any {
	merged := maps.Clone(under)
	for key, value := range over {
		below, isMap := merged[key].(map[string]any)
		if above, ok := value.(map[string]any); ok && isMap {
			value = mergeSettings(below, above)
		}
		merged[key] = value
	}
	return merged
}
