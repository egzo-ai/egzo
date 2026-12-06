// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/egzo-ai/egzo/internal/names"
)

// ResolvedProfile is an egress profile after extend and built-in services are applied.
type ResolvedProfile struct {
	Allow    []string                    `yaml:"allow"`
	Services map[string]*ResolvedService `yaml:"services"`
	SSH      map[string]*ResolvedSSH     `yaml:"ssh"`
}

type ResolvedService struct {
	Hosts      []string    `yaml:"hosts"`
	Paths      []string    `yaml:"paths,omitempty"`
	Credential *Credential `yaml:"credential,omitempty"`
	// Placeholder is the variable each agent of the profile gets, holding its own stand-in, which the proxy swaps for the secret.
	Placeholder string `yaml:"placeholder,omitempty"`
	// Fields and Headers are where the proxy swaps the stand-in, and nowhere else.
	Fields  []string `yaml:"fields,omitempty"`
	Headers []string `yaml:"headers,omitempty"`
	// GitCredentialHelper, when set, is git's credential helper for the hosts, which the agents of the profile get in their environment.
	GitCredentialHelper *GitCredentialHelper `yaml:"git_credential_helper,omitempty"`
	Inspect             bool                 `yaml:"inspect,omitempty"`
}

// SecretRef is the <vault>/<secret> of a service whose credential is a secret, or "".
func (s *ResolvedService) SecretRef() string {
	if s.Credential == nil || s.Credential.Method != MethodSecret {
		return ""
	}
	return s.Credential.Secret
}

// OAuth reports whether the service's credential is a sign-in.
func (s *ResolvedService) OAuth() bool {
	return s.Credential != nil && s.Credential.Method == MethodOAuth
}

const defaultProfile = "default"

type egressResolver struct {
	file     *File
	problems *problems
	done     map[string]*ResolvedProfile
	visiting map[string]bool
	// secrets are the references the profiles make: each declares its secret.
	secrets map[string]SecretRef
}

// resolveEgress resolves every profile, plus an empty default when none is defined: an
// undefined default denies everything. It also returns the secrets the profiles refer to, by reference.
func resolveEgress(file *File, p *problems) (map[string]*ResolvedProfile, map[string]SecretRef) {
	r := &egressResolver{
		file:     file,
		problems: p,
		done:     map[string]*ResolvedProfile{},
		visiting: map[string]bool{},
		secrets:  map[string]SecretRef{},
	}
	names := []string{defaultProfile}
	for name := range file.Egress {
		if name != defaultProfile {
			names = append(names, name)
		}
	}
	sort.Strings(names[1:])
	for _, name := range names {
		r.resolve(name, nil)
	}
	return r.done, r.secrets
}

func (r *egressResolver) resolve(name string, chain []string) *ResolvedProfile {
	if profile, ok := r.done[name]; ok {
		return profile
	}
	if r.visiting[name] {
		cycle := append(slices.Clone(chain[slices.Index(chain, name):]), name)
		r.problems.addf("egress profile extend cycle: %s", strings.Join(cycle, " -> "))
		return nil
	}
	definition, defined := r.file.Egress[name]
	if !defined && name != defaultProfile {
		return nil
	}

	r.visiting[name] = true
	defer delete(r.visiting, name)

	current := &ResolvedProfile{Services: map[string]*ResolvedService{}, SSH: map[string]*ResolvedSSH{}}
	if definition.Extend != "" {
		_, parentDefined := r.file.Egress[definition.Extend]
		if !parentDefined && definition.Extend != defaultProfile {
			r.problems.addf("egress profile %q extends unknown profile %q", name, definition.Extend)
		} else if parent := r.resolve(definition.Extend, append(chain, name)); parent != nil {
			current.Allow = slices.Clone(parent.Allow)
			for service, resolved := range parent.Services {
				copied := *resolved
				copied.Hosts = slices.Clone(resolved.Hosts)
				current.Services[service] = &copied
			}
			for server, resolved := range parent.SSH {
				copied := *resolved
				current.SSH[server] = &copied
			}
		}
	}

	for _, entry := range definition.Allow {
		entry = names.NormalizeHost(entry)
		if !validAllow(entry) {
			r.problems.addf("egress profile %q: invalid allow entry %q (use a host, *.domain or *)", name, entry)
			continue
		}
		if !slices.Contains(current.Allow, entry) {
			current.Allow = append(current.Allow, entry)
		}
	}

	serviceNames := make([]string, 0, len(definition.Services))
	for service := range definition.Services {
		serviceNames = append(serviceNames, service)
	}
	sort.Strings(serviceNames)
	for _, service := range serviceNames {
		r.applyService(name, current, service, definition.Services[service])
	}

	r.applySSH(name, current, definition.SSH)
	r.checkProfile(name, current)
	r.done[name] = current
	return current
}

func (r *egressResolver) applyService(profile string, current *ResolvedProfile, name string, entry ServiceEntry) {
	if entry.Def != nil && entry.Def.Extend != "" {
		r.extendService(profile, current, name, *entry.Def)
		return
	}
	if entry.Def == nil || entry.Def.Hosts == nil {
		r.bindService(profile, current, name, entry)
		return
	}
	r.defineService(profile, current, name, *entry.Def)
}

// bindService binds a credential to a service that already resolves, built in or inherited: a string (a secret
// reference) or an object without hosts, which names only the credential.
func (r *egressResolver) bindService(profile string, current *ResolvedProfile, name string, entry ServiceEntry) {
	credential := &Credential{Method: MethodSecret, Secret: entry.Ref, short: true}
	if entry.Def != nil {
		def := *entry.Def
		def.Credential = nil
		if entry.Def.Credential == nil || !reflect.DeepEqual(def, ServiceDef{}) {
			r.problems.addf("egress profile %q: service %q: an object without hosts binds a credential and names nothing else (credential: ...); a definition needs hosts", profile, name)
			return
		}
		copied := *entry.Def.Credential
		credential = &copied
	}
	existing := current.Services[name]
	if existing == nil {
		builtin, ok := builtinService(name)
		if !ok {
			known := append(builtinNames(), serviceKeys(current)...)
			if close := suggest(name, known); close != "" {
				r.problems.addf("egress profile %q: unknown service %q (did you mean %q?)", profile, name, close)
			} else {
				r.problems.addf("egress profile %q: unknown service %q (built-in services: %s)", profile, name, strings.Join(builtinNames(), ", "))
			}
			return
		}
		current.Services[name] = builtin
		existing = builtin
	}
	if !r.checkCredential(profile, name, credential) {
		return
	}
	switch {
	case existing.OAuth() && credential.Method != MethodOAuth:
		r.problems.addf("egress profile %q: service %q signs in with OAuth: bind it as %s: { credential: { method: oauth } }", profile, name, name)
	case existing.OAuth():
		if credential.TokenURL != "" || credential.RevokeURL != "" {
			r.problems.addf("egress profile %q: service %q: a binding cannot change the token_url or revoke_url of the service; define it with hosts instead", profile, name)
		}
	case credential.Method == MethodOAuth:
		r.problems.addf("egress profile %q: service %q takes a secret: it cannot be bound to a sign-in (method oauth)", profile, name)
	case existing.Placeholder == "":
		r.problems.addf("egress profile %q: service %q has no placeholder, so a secret cannot be bound to it", profile, name)
	default:
		existing.Credential = credential
	}
}

// extendService defines a service as a built-in one under another name: the built-in's hosts, paths, placeholder and
// token URLs, which follow egzo's, with a credential, paths and inspect of its own. Under its own name it has its own
// sign-in. Only a built-in can be extended: a service of the profile, its own or inherited, is in the profile already,
// where a copy on its hosts would be ambiguous.
func (r *egressResolver) extendService(profile string, current *ResolvedProfile, name string, def ServiceDef) {
	parent, ok := builtinService(def.Extend)
	if !ok {
		if close := suggest(def.Extend, builtinNames()); close != "" {
			r.problems.addf("egress profile %q: service %q extends %q, which is not a built-in service (did you mean %q?)", profile, name, def.Extend, close)
		} else {
			r.problems.addf("egress profile %q: service %q extends %q, which is not a built-in service (built-in services: %s)", profile, name, def.Extend, strings.Join(builtinNames(), ", "))
		}
		return
	}
	if def.Hosts != nil || def.Placeholder != "" || def.Fields != nil || def.Headers != nil || def.GitCredentialHelper != nil {
		r.problems.addf("egress profile %q: service %q extends %q: it keeps its hosts and placeholder; only credential, paths and inspect can be given", profile, name, def.Extend)
		return
	}
	extended := ServiceDef{Hosts: parent.Hosts, Paths: parent.Paths, Placeholder: parent.Placeholder,
		Fields: parent.Fields, Headers: parent.Headers, GitCredentialHelper: parent.GitCredentialHelper, Inspect: parent.Inspect || def.Inspect}
	if def.Paths != nil {
		extended.Paths = def.Paths
	}
	switch credential := def.Credential; {
	case credential == nil && (parent.OAuth() || parent.Placeholder != ""):
		hint := "credential: <vault>/<secret>"
		if parent.OAuth() {
			hint = "credential: { method: oauth }"
		}
		r.problems.addf("egress profile %q: service %q extends %q and needs its own credential (%s)", profile, name, def.Extend, hint)
		return
	case credential == nil:
	case parent.OAuth() && credential.Method != MethodOAuth:
		r.problems.addf("egress profile %q: service %q extends %q, which signs in with OAuth: give it credential: { method: oauth }", profile, name, def.Extend)
		return
	case !parent.OAuth() && credential.Method == MethodOAuth:
		r.problems.addf("egress profile %q: service %q extends %q, which takes a secret, not a sign-in: give it credential: <vault>/<secret>", profile, name, def.Extend)
		return
	case parent.OAuth() && (credential.TokenURL != "" || credential.RevokeURL != ""):
		r.problems.addf("egress profile %q: service %q extends %q: it keeps the token_url and revoke_url of %q; define it with hosts instead", profile, name, def.Extend, def.Extend)
		return
	case parent.OAuth():
		extended.Credential = &Credential{Method: MethodOAuth, TokenURL: parent.Credential.TokenURL, RevokeURL: parent.Credential.RevokeURL}
	default:
		copied := *credential
		extended.Credential = &copied
	}
	r.defineService(profile, current, name, extended)
}

// checkCredential validates a credential, fills in its method and declares its secret.
func (r *egressResolver) checkCredential(profile, name string, credential *Credential) bool {
	short := credential.short
	credential.short = false // a resolved credential is the same however it was written
	if credential.Method == "" && credential.Secret != "" {
		credential.Method = MethodSecret
	}
	switch credential.Method {
	case MethodSecret:
		if credential.TokenURL != "" || credential.RevokeURL != "" {
			r.problems.addf("egress profile %q: service %q: token_url and revoke_url belong to an oauth credential", profile, name)
			return false
		}
		if credential.Secret == "" && !short {
			r.problems.addf("egress profile %q: service %q: a secret credential needs its secret: <vault>/<secret>", profile, name)
			return false
		}
		return r.checkSecret(profile, fmt.Sprintf("service %q", name), credential.Secret)
	case MethodOAuth:
		valid := true
		if credential.Secret != "" {
			r.problems.addf("egress profile %q: service %q: an oauth credential reads no secret from a vault: the proxy captures the tokens at sign-in", profile, name)
			valid = false
		}
		for key, value := range map[string]string{"token_url": credential.TokenURL, "revoke_url": credential.RevokeURL} {
			if value != "" {
				if reason := endpointProblem(value); reason != "" {
					r.problems.addf("egress profile %q: service %q: %s %q %s", profile, name, key, value, reason)
					valid = false
				}
			}
		}
		return valid
	}
	r.problems.addf("egress profile %q: service %q: unknown credential method %q (methods: %s, %s)", profile, name, credential.Method, MethodSecret, MethodOAuth)
	return false
}

// endpointProblem says why raw cannot be an OAuth endpoint, or returns "": an https URL on port 443 of an exact host,
// which the proxy intercepts.
func endpointProblem(raw string) string {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Scheme != "https" || u.Opaque != "":
		return "is not an https URL"
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return "has credentials, a query or a fragment"
	case u.Port() != "" && u.Port() != "443":
		return "is not on port 443, the only port the proxy reaches"
	case !names.Host(names.NormalizeHost(u.Hostname())):
		return "does not name one exact host"
	}
	return ""
}

func (r *egressResolver) defineService(profile string, current *ResolvedProfile, name string, def ServiceDef) {
	original := def
	def.Hosts = make([]string, len(original.Hosts))
	for i, host := range original.Hosts {
		def.Hosts[i] = names.NormalizeHost(host)
	}
	valid := true
	if len(def.Hosts) == 0 {
		r.problems.addf("egress profile %q: service %q needs hosts", profile, name)
		valid = false
	}
	for _, host := range def.Hosts {
		if !validAllow(host) {
			r.problems.addf("egress profile %q: service %q has an invalid host %q", profile, name, host)
			valid = false
		}
	}
	oauth := def.Credential != nil && def.Credential.Method == MethodOAuth
	if def.Credential != nil {
		credential := *def.Credential
		def.Credential = &credential
		if !r.checkCredential(profile, name, def.Credential) {
			valid = false
		}
	}
	if oauth {
		if def.Placeholder != "" {
			r.problems.addf("egress profile %q: service %q: an oauth service has no placeholder: the proxy swaps the stand-in bearer token the client sends for the real one", profile, name)
			valid = false
		}
		if def.Credential.TokenURL == "" {
			r.problems.addf("egress profile %q: service %q: an oauth credential needs its token_url, where the client exchanges its code and refreshes", profile, name)
			valid = false
		}
	}
	// A secret binds to exact hosts: "*.example.com" would hand it to every subdomain, including
	// ones somebody else controls. A wildcard service without a secret is an allow entry.
	if def.Placeholder != "" || oauth {
		for _, host := range def.Hosts {
			if strings.HasPrefix(host, "*") {
				r.problems.addf("egress profile %q: service %q: a secret binds to exact hosts, %q is a wildcard", profile, name, host)
				valid = false
			}
		}
	}
	switch {
	case def.Placeholder != "" && def.Credential == nil:
		r.problems.addf("egress profile %q: service %q has a placeholder but no secret to stand for", profile, name)
		valid = false
	case def.Placeholder == "" && def.Credential != nil && !oauth:
		r.problems.addf("egress profile %q: service %q has a secret but no placeholder, so no agent could use it", profile, name)
		valid = false
	}
	if def.Paths != nil {
		switch {
		case def.Placeholder == "" && !oauth:
			r.problems.addf("egress profile %q: service %q: paths limit where a placeholder is swapped or an oauth credential its token, and the service has neither", profile, name)
			valid = false
		case len(def.Paths) == 0:
			r.problems.addf("egress profile %q: service %q: paths is empty, so nothing would be swapped; leave it out to swap on every path", profile, name)
			valid = false
		}
		for _, prefix := range def.Paths {
			if reason := PathPrefixProblem(prefix); reason != "" {
				r.problems.addf("egress profile %q: service %q: path %q %s", profile, name, prefix, reason)
				valid = false
			}
		}
	}
	if def.Placeholder != "" {
		if reason := placeholderProblem(def.Placeholder); reason != "" {
			r.problems.addf("egress profile %q: service %q: placeholder %q %s", profile, name, def.Placeholder, reason)
			valid = false
		}
	}
	if !r.checkPlaceholderPlaces(profile, name, def) {
		valid = false
	}
	if !valid {
		return
	}
	resolved := &ResolvedService{Hosts: slices.Clone(def.Hosts), Paths: slices.Clone(def.Paths), Credential: def.Credential, Placeholder: def.Placeholder,
		Fields: slices.Clone(def.Fields), Headers: slices.Clone(def.Headers), GitCredentialHelper: def.GitCredentialHelper, Inspect: def.Inspect}
	current.Services[name] = resolved
}

func serviceKeys(profile *ResolvedProfile) []string {
	names := make([]string, 0, len(profile.Services))
	for name := range profile.Services {
		names = append(names, name)
	}
	return names
}

// checkSecret validates a <vault>/<secret> reference against the declared vaults and, when it is valid,
// declares the secret. The reference is split at the first '/': a vault name has none, a secret name can.
func (r *egressResolver) checkSecret(profile, what, ref string) bool {
	problem, ok := declareSecret(r.file, r.secrets, ref)
	if problem != "" {
		r.problems.addf("egress profile %q: %s: %s", profile, what, problem)
	}
	return ok
}

// declareSecret validates a <vault>/<secret> reference against the declared vaults and, when it is valid, adds it
// to secrets. The problem is "" when there is nothing to report: a vault whose own problem checkVaults reports
// is not valid either.
func declareSecret(file *File, secrets map[string]SecretRef, ref string) (problem string, ok bool) {
	vaultName, secret, found := strings.Cut(ref, "/")
	if !found || vaultName == "" || secret == "" {
		return fmt.Sprintf("invalid secret reference %q (want <vault>/<secret>)", ref), false
	}
	vault, known := file.Vaults[vaultName]
	if vaultName == EnvVault {
		vault, known = Vault{Backend: EnvBackend}, true
	}
	if !known {
		return fmt.Sprintf("secret reference %q names unknown vault %q (%s)", ref, vaultName, vaultList(file.Vaults)), false
	}
	if vaultName != EnvVault && !slices.Contains(vaultBackends, vault.Backend) {
		return "", false
	}
	if reason := secretNameProblem(vault.Backend, secret); reason != "" {
		return fmt.Sprintf("secret reference %q: the name %q %s", ref, secret, reason), false
	}
	secrets[ref] = SecretRef{Vault: vaultName, Name: secret, Backend: vault.Backend}
	return "", true
}

// vaultList names the vaults, for an error about a reference to another one: the built-in env first, then the declared ones.
func vaultList(vaults map[string]Vault) string {
	names := []string{EnvVault + " (the environment)"}
	for _, name := range slices.Sorted(maps.Keys(vaults)) {
		if name != EnvVault {
			names = append(names, name)
		}
	}
	return "vaults: " + strings.Join(names, ", ")
}

// checkPlaceholderPlaces checks where a placeholder may go: a placeholder is swapped only in the fields and headers its
// service names, so it needs one (a default would swap it where a site echoes it back), and only a placeholder has them.
func (r *egressResolver) checkPlaceholderPlaces(profile, name string, def ServiceDef) bool {
	switch {
	case def.Placeholder == "" && (def.Fields != nil || def.Headers != nil || def.GitCredentialHelper != nil):
		r.problems.addf("egress profile %q: service %q: fields, headers and git_credential_helper say where a placeholder goes, and the service has no placeholder", profile, name)
		return false
	case def.Placeholder == "":
		return true
	case len(def.Fields) == 0 && len(def.Headers) == 0:
		r.problems.addf("egress profile %q: service %q has a placeholder but no fields or headers: say where the proxy may put the secret, "+
			"such as fields: [password] (a form or JSON field) or headers: [X-Api-Key]; it swaps the placeholder nowhere else", profile, name)
		return false
	}
	valid := true
	for _, field := range def.Fields {
		if field == "" {
			r.problems.addf("egress profile %q: service %q: field %q is empty", profile, name, field)
			valid = false
		}
	}
	for _, header := range def.Headers {
		if !headerName(header) {
			r.problems.addf("egress profile %q: service %q: header %q is not a header name", profile, name, header)
			valid = false
		}
	}
	if helper := def.GitCredentialHelper; helper != nil {
		if !slices.ContainsFunc(def.Headers, func(h string) bool { return strings.EqualFold(h, "Authorization") }) {
			r.problems.addf("egress profile %q: service %q: git_credential_helper: git sends the credential in the Authorization header, "+
				"and the service's headers do not have it: add Authorization to headers", profile, name)
			valid = false
		}
		if !gitUsername(helper.Username) {
			r.problems.addf("egress profile %q: service %q: git_credential_helper: username %q must be letters, digits and . _ @ + -", profile, name, helper.Username)
			valid = false
		}
	}
	return valid
}

// gitUsername reports whether name can be the user name git's credential helper answers with: not empty, and nothing
// that could end the helper's line or the shell word it is written in.
func gitUsername(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._@+-", c)) {
			return false
		}
	}
	return true
}

// headerName reports whether name is an HTTP header name (a token, RFC 9110 5.1).
func headerName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)) {
			return false
		}
	}
	return true
}

// placeholderProblem says why name cannot be a placeholder variable, or returns "".
func placeholderProblem(name string) string {
	switch {
	case !envName.MatchString(name):
		return "is not a valid environment variable name"
	case placeholderReserved(name):
		return "is a variable egzo sets itself"
	}
	return ""
}

// checkProfile enforces the rules that need the fully merged profile.
func (r *egressResolver) checkProfile(name string, profile *ResolvedProfile) {
	names := serviceKeys(profile)
	sort.Strings(names)
	for _, service := range names {
		resolved := profile.Services[service]
		if resolved.Placeholder != "" && resolved.SecretRef() == "" {
			r.problems.addf("egress profile %q: service %q needs a secret; bind one as %s: <vault>/<secret>", name, service, service)
		}
	}
	holders := map[string]string{}
	for _, service := range names {
		placeholder := profile.Services[service].Placeholder
		if placeholder == "" {
			continue
		}
		if other, taken := holders[placeholder]; taken {
			r.problems.addf("egress profile %q: services %q and %q share the placeholder variable %s", name, other, service, placeholder)
			continue
		}
		holders[placeholder] = service
	}
	for i, a := range names {
		for _, b := range names[i+1:] {
			left, right := profile.Services[a], profile.Services[b]
			if left.OAuth() && right.OAuth() {
				// The proxy would take the first by name for the token URL and the bearer swap: the other would never sign in.
				for _, host := range left.Hosts {
					if slices.Contains(right.Hosts, host) {
						r.problems.addf("egress profile %q: OAuth services %q and %q both cover host %q: a profile has one sign-in per host; put the other in a profile of its own", name, a, b, host)
					}
				}
				if left.Credential.TokenURL == right.Credential.TokenURL {
					r.problems.addf("egress profile %q: OAuth services %q and %q share the token URL %s: a profile has one sign-in per token URL; put the other in a profile of its own", name, a, b, left.Credential.TokenURL)
				}
				continue
			}
			same := sameSwap(left, right)
			if same && slices.Equal(left.Paths, right.Paths) {
				continue
			}
			for _, host := range left.Hosts {
				switch {
				case !slices.Contains(right.Hosts, host):
				case same:
					// One service decides where the credential of a host goes: two would leave the other's paths unused.
					r.problems.addf("egress profile %q: services %q and %q put the same credential on host %q with different paths; list every prefix in one service", name, a, b, host)
				default:
					r.problems.addf("egress profile %q: services %q and %q both cover host %q with different credentials", name, a, b, host)
				}
			}
		}
	}
}

// sameSwap reports whether two services swap the same secret for the same stand-in in the same places.
func sameSwap(a, b *ResolvedService) bool {
	return a.SecretRef() == b.SecretRef() && a.Placeholder == b.Placeholder && slices.Equal(a.Fields, b.Fields) && slices.Equal(a.Headers, b.Headers) &&
		(a.GitCredentialHelper == nil) == (b.GitCredentialHelper == nil) && (a.GitCredentialHelper == nil || *a.GitCredentialHelper == *b.GitCredentialHelper)
}

// validAllow reports whether entry is a host, *.<host> or *.
func validAllow(entry string) bool {
	switch {
	case entry == "*":
		return true
	case strings.HasPrefix(entry, "*."):
		return names.Host(strings.TrimPrefix(entry, "*."))
	}
	return names.Host(entry)
}

// reaches reports whether a profile lets an agent reach host.
func (p *ResolvedProfile) reaches(host string) bool {
	for _, pattern := range p.Allow {
		if MatchHost(pattern, host) {
			return true
		}
	}
	for _, service := range p.Services {
		for _, pattern := range service.Hosts {
			if MatchHost(pattern, host) {
				return true
			}
		}
	}
	return false
}

// MatchHost reports whether an allow pattern (a host, *.domain or *) covers host.
func MatchHost(pattern, host string) bool {
	switch {
	case pattern == "*":
		return true
	case strings.HasPrefix(pattern, "*."):
		return strings.HasSuffix(host, pattern[1:])
	}
	return pattern == host
}
