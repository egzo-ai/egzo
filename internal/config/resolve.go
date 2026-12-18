// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/docker/go-units"
	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/names"
)

// Resolved is the fully resolved project: what `egzo project check --resolved` prints.
type Resolved struct {
	// Secrets maps "vault/name" to where that secret is read from. It is never printed.
	Secrets map[string]SecretRef `yaml:"-"`
	Name    string               `yaml:"name"`
	// Hub is the hub the project links to, when it names one.
	Hub *ResolvedHub `yaml:"hub,omitempty"`
	// LocalPorts is set when the project turns local ports on.
	LocalPorts *ResolvedLocalPorts `yaml:"local_ports,omitempty"`
	// FeaturesOff is the features of the link the project turned off, sorted.
	FeaturesOff []string `yaml:"features_off,omitempty"`
	// SecretKey is the reference of the project's secret key, which seals what egzo keeps at rest.
	SecretKey  string                       `yaml:"secret_key"`
	Vaults     map[string]ResolvedVault     `yaml:"vaults,omitempty"`
	Workspaces map[string]ResolvedWorkspace `yaml:"workspaces"`
	Agents     map[string]ResolvedAgent     `yaml:"agents"`
	Egress     map[string]*ResolvedProfile  `yaml:"egress"`
	// Jobs are the job templates an agent may request, by name; nil when the file has no jobs section.
	Jobs  map[string]ResolvedJob `yaml:"jobs,omitempty"`
	Proxy *ResolvedProxy         `yaml:"proxy,omitempty"`
}

// ResolvedJob is one job template with its defaults: what a request of it may name, and how its container runs.
type ResolvedJob struct {
	// Secrets and Services are the allowlists, by reference and by name, with the description agents read. A job secret's
	// reference is itself the declaration: the value is one egzo reads at `up`, for the jobs feature to hand out only to an
	// approved job.
	Secrets  map[string]string `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Services map[string]string `yaml:"services,omitempty" json:"services,omitempty"`
	// ResolvedContainer is how the container runs, as for an agent. `up` pins Image to a digest and publishes the template with
	// no Build: the image it built is the one pinned.
	ResolvedContainer `yaml:",inline"`
	Timeout           string `yaml:"timeout" json:"timeout"`
}

// MarshalYAML writes the job with its keys in the order the resolved output has always had.
func (j ResolvedJob) MarshalYAML() (any, error) {
	type plain ResolvedJob
	return inOrder(plain(j), "secrets", "services", "image", "build", "timeout", "egress", "runtime", "resources")
}

// ResolvedContainer is Container with its defaults: what an agent template and a job template both say of their container. A job
// request's hash covers every field of it (control's job hash tests check that none is left out), so a person approves exactly
// what the job's container gets.
type ResolvedContainer struct {
	Image string         `yaml:"image,omitempty" json:"image"`
	Build *ResolvedBuild `yaml:"build,omitempty" json:"build,omitempty"`
	// Runtime is nil for the engine's default.
	Runtime *Runtime `yaml:"runtime,omitempty" json:"runtime,omitempty"`
	// Egress is the profile the container reaches the network under: `default` when the file names none.
	Egress    string    `yaml:"egress" json:"egress"`
	Resources Resources `yaml:"resources,omitempty" json:"resources,omitempty"`
}

// TemplateContainer is one template's container, an agent's or a job's, and what names it.
type TemplateContainer struct {
	Kind string // agent or job
	Name string
	ResolvedContainer
}

// Subject names the template in a message: `agent "coder"` or `job "deploy"`.
func (t TemplateContainer) Subject() string { return fmt.Sprintf("%s %q", t.Kind, t.Name) }

// Containers is the container of every template of the project: the agents', then the jobs', each sorted by name. What applies to
// any container (a runtime, an image) goes through it, so it reaches both kinds.
func (r *Resolved) Containers() []TemplateContainer {
	var out []TemplateContainer
	for _, name := range slices.Sorted(maps.Keys(r.Agents)) {
		out = append(out, TemplateContainer{"agent", name, r.Agents[name].ResolvedContainer})
	}
	for _, name := range slices.Sorted(maps.Keys(r.Jobs)) {
		out = append(out, TemplateContainer{"job", name, r.Jobs[name].ResolvedContainer})
	}
	return out
}

// inOrder encodes v, a struct, as a mapping with its keys in order; a key order does not name comes after them. An agent and a
// job embed their ResolvedContainer as a block, and the resolved output keeps the order it had before they did.
func inOrder(v any, order ...string) (*yaml.Node, error) {
	var node yaml.Node
	if err := node.Encode(v); err != nil {
		return nil, err
	}
	rank := func(key string) int {
		if i := slices.Index(order, key); i >= 0 {
			return i
		}
		return len(order)
	}
	pairs := make([][2]*yaml.Node, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		pairs = append(pairs, [2]*yaml.Node{node.Content[i], node.Content[i+1]})
	}
	slices.SortStableFunc(pairs, func(a, b [2]*yaml.Node) int { return rank(a[0].Value) - rank(b[0].Value) })
	node.Content = node.Content[:0]
	for _, pair := range pairs {
		node.Content = append(node.Content, pair[0], pair[1])
	}
	return &node, nil
}

// DefaultJobTimeout is how long a job may run when its timeout is left out.
const DefaultJobTimeout = "10m"

// UnusedVaults are the warnings `project check` gives about the vaults nothing refers to. They are not warnings
// of Resolve: every command would print them, and only the check is about the file.
func (r *Resolved) UnusedVaults() []string {
	var warnings []string
	for _, vault := range slices.Sorted(maps.Keys(r.Vaults)) {
		if len(r.Vaults[vault].Secrets) == 0 {
			warnings = append(warnings, fmt.Sprintf("warning: vault %q: nothing refers to a secret in it", vault))
		}
	}
	return warnings
}

// UnreachableRemotes are the warnings `project check` gives about the git workspaces an agent template cannot fetch: the base
// clone and the fetch before each worktree go through the proxy as the egress profile of a template that lists the workspace,
// so the remote's host must be one the profile reaches, on port 443, the only one the proxy serves. A private repository also
// needs a service with its token, which cannot be told from the file. Like UnusedVaults, they are not warnings of Resolve.
func (r *Resolved) UnreachableRemotes() []string {
	var warnings []string
	for _, name := range slices.Sorted(maps.Keys(r.Workspaces)) {
		git := r.Workspaces[name].Git
		if git == nil {
			continue
		}
		remote, err := url.Parse(git.URL)
		if err != nil || remote.Hostname() == "" {
			continue // the file's validation says why
		}
		host := strings.ToLower(remote.Hostname())
		if port := remote.Port(); port != "" && port != "443" {
			warnings = append(warnings, fmt.Sprintf(
				"warning: workspace %q: its git remote is on port %s; the proxy lets agents reach HTTPS on port 443 only, so it cannot be cloned or fetched",
				name, port))
			continue
		}
		for _, agentName := range slices.Sorted(maps.Keys(r.Agents)) {
			agent := r.Agents[agentName]
			if !slices.ContainsFunc(agent.Workspaces, func(m Mount) bool { return m.Name == name }) {
				continue
			}
			profileName := agent.Egress
			if profileName == "" {
				profileName = defaultProfile
			}
			profile := r.Egress[profileName]
			if profile == nil || profile.reaches(host) {
				continue
			}
			warnings = append(warnings, fmt.Sprintf(
				"warning: agent %q cannot reach %s, the git remote of workspace %q, with egress profile %q: add it to the profile's allow, or a service for it (github for github.com)",
				agentName, host, name, profileName))
		}
	}
	return warnings
}

// ResolvedVault is a vault and the names of the secrets the file refers to in it, sorted.
type ResolvedVault struct {
	Backend string   `yaml:"backend"`
	Secrets []string `yaml:"secrets"`
}

// SecretRef is one secret of a vault: the vault a reference names, its name there and that vault's backend.
type SecretRef struct {
	Vault, Name, Backend string
}

// ResolvedProxy is what the file says about the proxy sidecar; nil when it says nothing.
// ResolvedHub is a hub's address, without a trailing slash, and the path of the CA of its certificate.
type ResolvedHub struct {
	URL string `yaml:"url"`
	CA  string `yaml:"ca,omitempty"`
}

type ResolvedProxy struct {
	Image    string    `yaml:"image,omitempty"`
	Upstream *Upstream `yaml:"upstream,omitempty"`
}

// ResolvedAgent is one agent template with its defaults: the container settings every template has (ResolvedContainer), and
// what only an agent has.
type ResolvedAgent struct {
	Harness           string `yaml:"harness"`
	ResolvedContainer `yaml:",inline"`
	Workdir           string            `yaml:"workdir"`
	Workspaces        []Mount           `yaml:"workspaces"`
	Model             string            `yaml:"model,omitempty"`
	Prompt            string            `yaml:"prompt,omitempty"`
	Permissions       string            `yaml:"permissions"`
	Env               map[string]string `yaml:"env,omitempty"`
	Inject            ResolvedInject    `yaml:"inject"`
	// Ports are the declared ports by name; nil when the template declares none.
	Ports map[string]ResolvedPort `yaml:"ports,omitempty" json:",omitempty"`
	// KeepCapabilities is drop_capabilities: false. Stored inverted so that the zero value, in a struct built in code or a template
	// published before the setting existed, is the hardened one; the resolved YAML says drop_capabilities (MarshalYAML).
	KeepCapabilities bool `yaml:"-" json:",omitempty"`
	// CapAdd and SecurityOpt are the file's cap_add and security_opt (see Agent).
	CapAdd      []string `yaml:"cap_add,omitempty" json:",omitempty"`
	SecurityOpt []string `yaml:"security_opt,omitempty" json:",omitempty"`
	// Spawns is what its instances may spawn (see Agent.Spawns): the control sidecar reads it from the published templates.
	Spawns []string `yaml:"spawns,omitempty" json:",omitempty"`
	// Jobs is what its instances may request (see Agent.Jobs): the control sidecar reads it from the published templates.
	Jobs []string `yaml:"jobs,omitempty" json:",omitempty"`
}

// MarshalYAML writes the agent as the file would, with drop_capabilities filled in, and its keys in the order the resolved output
// has always had.
func (a ResolvedAgent) MarshalYAML() (any, error) {
	type plain ResolvedAgent
	return inOrder(struct {
		plain            `yaml:",inline"`
		DropCapabilities bool `yaml:"drop_capabilities"`
	}{plain(a), !a.KeepCapabilities}, "harness", "image", "build", "runtime", "workdir", "egress", "workspaces", "model", "prompt",
		"resources", "permissions", "env", "inject", "ports", "cap_add", "security_opt", "spawns", "jobs", "drop_capabilities")
}

// ResolvedPort is a declared port: its number and its protocol (http, tcp or udp).
type ResolvedPort struct {
	Port     int    `yaml:"port" json:"port"`
	Protocol string `yaml:"protocol" json:"protocol"`
}

// String is the form the file writes, PORT/PROTOCOL.
func (r ResolvedPort) String() string { return fmt.Sprintf("%d/%s", r.Port, r.Protocol) }

// ResolvedLocalPorts is local_ports with its defaults applied.
type ResolvedLocalPorts struct {
	Bind       string `yaml:"bind" json:"bind"`
	Host       string `yaml:"host" json:"host"`
	PoolLow    int    `yaml:"pool_low" json:"pool_low"`
	PoolHigh   int    `yaml:"pool_high" json:"pool_high"`
	MaxExposed int    `yaml:"max_exposed" json:"max_exposed"`
}

// Defaults of local_ports.
const (
	DefaultPoolLow    = 20000
	DefaultPoolHigh   = 29999
	DefaultMaxExposed = 10
)

// MaxPorts is the most ports a template declares: the bound that keeps the status lines small.
const MaxPorts = 32

var portName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// Port protocols.
const (
	ProtocolHTTP = "http"
	ProtocolTCP  = "tcp"
	ProtocolUDP  = "udp"
)

// ParsePort reads PORT/PROTOCOL.
func ParsePort(raw string) (ResolvedPort, bool) {
	number, protocol, ok := strings.Cut(raw, "/")
	if !ok || (protocol != ProtocolHTTP && protocol != ProtocolTCP && protocol != ProtocolUDP) {
		return ResolvedPort{}, false
	}
	n, err := strconv.Atoi(number)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != number {
		return ResolvedPort{}, false
	}
	return ResolvedPort{Port: n, Protocol: protocol}, true
}

// resolveFeaturesOff checks features.off: what can be turned off, each once.
func resolveFeaturesOff(off []string, p *problems) []string {
	var kept []string
	for _, name := range off {
		switch {
		case name == "core":
			p.addf("features.off: core cannot be turned off: every link needs it")
		case !slices.Contains(Switchable, name):
			p.addf("features.off: %q is not a feature of the link; it can turn off %s", name, strings.Join(Switchable, ", "))
		case !slices.Contains(kept, name):
			kept = append(kept, name)
		}
	}
	slices.Sort(kept)
	return kept
}

// resolveLocalPorts checks local_ports and applies its defaults.
func resolveLocalPorts(local *LocalPorts, p *problems) *ResolvedLocalPorts {
	if local == nil {
		return nil
	}
	resolved := &ResolvedLocalPorts{Bind: local.Bind, Host: local.Host, PoolLow: DefaultPoolLow, PoolHigh: DefaultPoolHigh, MaxExposed: DefaultMaxExposed}
	ip := net.ParseIP(local.Bind)
	switch {
	case local.Bind == "":
		p.addf("local_ports: bind is required: the IP address to listen on, such as 127.0.0.1")
	case ip == nil:
		p.addf("local_ports: bind %q is not an IP address", local.Bind)
	case ip.IsUnspecified() && local.Host == "":
		p.addf("local_ports: host is required when bind is %s: the name or address people use to reach this machine", local.Bind)
	}
	if resolved.Host == "" {
		resolved.Host = local.Bind
	}
	if local.Pool != "" {
		low, high, ok := parsePool(local.Pool)
		if !ok {
			p.addf("local_ports: pool %q is not a range like 20000-29999 within 1 to 65535", local.Pool)
		} else {
			resolved.PoolLow, resolved.PoolHigh = low, high
		}
	}
	if local.MaxExposed != nil {
		if *local.MaxExposed < 1 {
			p.addf("local_ports: max_exposed must be at least 1")
		} else {
			resolved.MaxExposed = *local.MaxExposed
		}
	}
	return resolved
}

func parsePool(raw string) (low, high int, ok bool) {
	a, b, found := strings.Cut(raw, "-")
	if !found {
		return 0, 0, false
	}
	low, err1 := strconv.Atoi(a)
	high, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil || low < 1 || high > 65535 || low > high {
		return 0, 0, false
	}
	return low, high, true
}

// resolvePorts checks the ports an agent declares. The checks that need the project (local_ports, hub) are made here
// too: a port that could never open is refused when the file is read.
func resolvePorts(agent string, ports map[string]string, resolved *Resolved, p *problems) map[string]ResolvedPort {
	if len(ports) == 0 {
		return nil
	}
	if len(ports) > MaxPorts {
		p.addf("agent %q: %d ports are declared, at most %d are allowed", agent, len(ports), MaxPorts)
	}
	out := map[string]ResolvedPort{}
	byNumber := map[int][]bool{} // for each number, whether each port seen is udp
	raw := 0                     // tcp and udp ports, which a relay opens
	for _, name := range slices.Sorted(maps.Keys(ports)) {
		if len(name) > 32 || !portName.MatchString(name) {
			p.addf("agent %q: port name %q must start with a lowercase letter, hold only lowercase letters, digits and dashes, and be at most 32 characters", agent, name)
			continue
		}
		port, ok := ParsePort(ports[name])
		if !ok {
			p.addf("agent %q: port %q is %q, not PORT/PROTOCOL: a number from 1 to 65535, then http, tcp or udp, like 5173/http", agent, name, ports[name])
			continue
		}
		out[name] = port
		// http runs over tcp, so it takes the tcp side of a number
		if slices.Contains(byNumber[port.Port], port.Protocol == ProtocolUDP) {
			p.addf("agent %q: port %d is declared twice: only one tcp and one udp port can share a number", agent, port.Port)
		}
		byNumber[port.Port] = append(byNumber[port.Port], port.Protocol == ProtocolUDP)
		if port.Protocol != ProtocolHTTP {
			raw++
			if resolved.LocalPorts == nil {
				p.addf("agent %q: port %q is %s, which opens only as a local port: add local_ports to the file", agent, name, port.Protocol)
			}
		} else if resolved.Hub == nil && resolved.LocalPorts == nil {
			p.addf("agent %q: port %q is http and could never open: name a hub, or add local_ports to the file", agent, name)
		}
	}
	if resolved.LocalPorts != nil && raw > resolved.LocalPorts.MaxExposed {
		p.addf("agent %q: %d tcp and udp ports are declared but local_ports.max_exposed is %d: they could not all be open at once", agent, raw, resolved.LocalPorts.MaxExposed)
	}
	return out
}

// resolveJobs checks the jobs section (#363): one job template per name, each with the allowlists of secrets and services a
// request of it may name, and how its container runs. It adds the secrets the allowlists declare to secrets, so that `project
// check` reads their values and `up` has them ready for the jobs feature. A nil section is no jobs, and no agent may request one.
func resolveJobs(file *File, dir string, egress map[string]*ResolvedProfile, secrets map[string]SecretRef, p *problems) map[string]ResolvedJob {
	if len(file.Jobs) == 0 {
		return nil
	}
	resolved := make(map[string]ResolvedJob, len(file.Jobs))
	for _, name := range slices.Sorted(maps.Keys(file.Jobs)) {
		resolved[name] = resolveJob(file, dir, name, file.Jobs[name], egress, secrets, p)
	}
	return resolved
}

// resolveJob checks one job template: what a request of it may name, and how its container runs.
func resolveJob(file *File, dir, name string, job Job, egress map[string]*ResolvedProfile, secrets map[string]SecretRef, p *problems) ResolvedJob {
	subject := fmt.Sprintf("job %q", name)
	container, profile := resolveContainer(subject, job.Container, dir, egress, p)
	resolved := ResolvedJob{ResolvedContainer: container, Timeout: DefaultJobTimeout}
	if job.Image == "" && job.Build == nil {
		p.addf("%s: image or build is required: the image a job's container runs, like alpine:3, or the one `up` builds", subject)
	}
	if job.Timeout != "" {
		if timeout, err := time.ParseDuration(job.Timeout); err != nil || timeout <= 0 {
			p.addf("%s: timeout %q is not a positive duration like 30s or 10m", subject, job.Timeout)
		} else {
			resolved.Timeout = job.Timeout
		}
	}
	if job.Runtime != nil && job.Runtime.Disk != "" {
		p.addf("%s: runtime disk %q has no effect: a job has no volumes, only its bundle mounted read-only", subject, job.Runtime.Disk)
	}
	resolved.Secrets = resolveJobSecrets(name, job.Secrets, file, secrets, p)
	// A service the job's own profile does not declare with a credential would give it nothing: the proxy makes the job's
	// stand-ins from that profile (#365). resolveContainer already reported a profile that is not there.
	if profile != nil {
		resolved.Services = resolveJobServices(name, resolved.Egress, job.Services, profile, p)
	}
	return resolved
}

// resolveContainer checks what an agent template and a job template both say of their container, and applies its defaults: the
// build's, and the default egress profile. subject is `agent "coder"` or `job "deploy"`. It returns the container's egress
// profile too, nil when it is not defined.
func resolveContainer(subject string, c Container, dir string, egress map[string]*ResolvedProfile, p *problems) (ResolvedContainer, *ResolvedProfile) {
	resolved := ResolvedContainer{Image: c.Image, Build: resolveBuild(subject, c, dir, p), Runtime: c.Runtime, Egress: c.Egress, Resources: c.Resources}
	if strings.ContainsAny(c.Image, " \t\n") {
		p.addf("%s: image %q is not an image name", subject, c.Image)
	}
	if resolved.Egress == "" {
		resolved.Egress = defaultProfile
	}
	profile, ok := egress[resolved.Egress]
	if !ok {
		p.addf("%s: egress profile %q is not defined under egress:", subject, resolved.Egress)
	}
	checkResources(subject, c.Resources, p)
	checkRuntime(subject, c.Runtime, p)
	checkRuntimeResources(subject, c.Runtime, c.Resources, p)
	return resolved, profile
}

// resolveJobSecrets checks the secrets a job may request. Each is named by its full reference, <vault>/<name>, like every other
// secret of the file: the list is the declaration, so `project check` reads the values and `up` has them ready. The description
// is what an agent knows of a secret before it writes a job.
func resolveJobSecrets(job string, raw map[string]string, file *File, secrets map[string]SecretRef, p *problems) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	resolved := map[string]string{}
	for _, ref := range slices.Sorted(maps.Keys(raw)) {
		description := raw[ref]
		if strings.TrimSpace(description) == "" {
			p.addf("job %q: secrets: %s needs a description: what an agent may expect of it", job, ref)
		}
		if ref == file.SecretKey {
			p.addf("job %q: secrets: %s is the project's secret key: it seals what egzo keeps at rest, and is not for jobs", job, ref)
			continue
		}
		if problem, ok := declareSecret(file, secrets, ref); !ok {
			if problem != "" { // a vault with an invalid backend is reported once, by the vault
				p.addf("job %q: secrets: %s", job, problem)
			}
			continue
		}
		resolved[ref] = description
	}
	return resolved
}

// resolveJobServices checks the services a job may request: service names its egress profile declares with a credential, each
// with the description an agent knows of it. A job gets a stand-in made for it alone, which the proxy swaps for the service's
// credential (#365), so a service without one would give the job nothing.
func resolveJobServices(job, egress string, raw map[string]string, profile *ResolvedProfile, p *problems) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	resolved := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		description := raw[name]
		if strings.TrimSpace(description) == "" {
			p.addf("job %q: services: %q needs a description: what an agent may expect of it", job, name)
		}
		service := profile.Services[name]
		switch {
		case service == nil:
			p.addf("job %q: services: %q is not a service the job's egress profile %q declares: name it under that profile's "+
				"services with its credential", job, name, egress)
		case service.Credential == nil:
			p.addf("job %q: services: %q is declared without a credential: a job gets a stand-in for it, which the proxy swaps "+
				"for the service's credential", job, name)
		case service.OAuth():
			p.addf("job %q: services: %q is an OAuth service: a job has no sign-in, so the proxy has no token to put in its "+
				"stand-in's place. Name a service with a secret credential", job, name)
		default:
			resolved[name] = description
		}
	}
	return resolved
}

// ResolvedBuild is an agent's build with its defaults: the context as the file wrote it (relative to the project
// file) and the Dockerfile relative to the context.
type ResolvedBuild struct {
	Context    string            `yaml:"context"`
	Dockerfile string            `yaml:"dockerfile"`
	Args       map[string]string `yaml:"args,omitempty"`
	Target     string            `yaml:"target,omitempty"`
}

// HarnessImageArg is the build argument that carries the stock image of the agent's harness, at the CLI's version.
const HarnessImageArg = "EGZO_HARNESS_IMAGE"

// HarnessDockerImageArg is the build argument that carries the stock image of the agent's harness with Docker inside, at the
// CLI's version: what an extended -docker image starts from.
const HarnessDockerImageArg = "EGZO_HARNESS_DOCKER_IMAGE"

// ResolvedInject is how messages reach the agent's terminal, with defaults applied.
type ResolvedInject struct {
	HumanQuiet string `yaml:"human_quiet"`
	AckTimeout string `yaml:"ack_timeout"`
	IdleSignal string `yaml:"idle_signal"`
	Quiescence string `yaml:"quiescence"`
}

// harnessesThatReportState report their own state (`egzo state`); the others are watched by their output.
var harnessesThatReportState = map[string]bool{"claude-code": true, "opencode": true}

func resolveInject(name string, agent Agent, p *problems) ResolvedInject {
	inject := ResolvedInject{HumanQuiet: "30s", AckTimeout: "60s", IdleSignal: "quiescence", Quiescence: "5s"}
	if harnessesThatReportState[agent.Harness] {
		inject.IdleSignal = "state"
	}
	if agent.Inject == nil {
		return inject
	}
	duration := func(key, value string, target *string) {
		if value == "" {
			return
		}
		if parsed, err := time.ParseDuration(value); err != nil || parsed <= 0 {
			p.addf("agent %q: inject.%s %q is not a positive duration like 30s or 2m", name, key, value)
			return
		}
		*target = value
	}
	duration("human_quiet", agent.Inject.HumanQuiet, &inject.HumanQuiet)
	duration("ack_timeout", agent.Inject.AckTimeout, &inject.AckTimeout)
	duration("quiescence", agent.Inject.Quiescence, &inject.Quiescence)
	switch agent.Inject.IdleSignal {
	case "":
	case "state", "quiescence":
		inject.IdleSignal = agent.Inject.IdleSignal
	default:
		p.addf("agent %q: inject.idle_signal %q is not state or quiescence", name, agent.Inject.IdleSignal)
	}
	return inject
}

func checkResources(subject string, r Resources, p *problems) {
	if r.CPUs < 0 {
		p.addf("%s: resources.cpus must not be negative", subject)
	}
	if r.Pids < 0 {
		p.addf("%s: resources.pids must not be negative", subject)
	}
	if r.Memory != "" {
		if bytes, err := units.RAMInBytes(r.Memory); err != nil || bytes <= 0 {
			p.addf("%s: resources.memory %q is not a size like 512m or 4g", subject, r.Memory)
		}
	}
}

// checkRuntimeResources applies the rule a named runtime has: Kata's VM does not start with CPUs and no memory limit (Kata 4.4.0,
// #330). egzo cannot tell a runtime's kind before the start, so any template that names a runtime is asked for both.
func checkRuntimeResources(subject string, runtime *Runtime, r Resources, p *problems) {
	if runtime != nil && runtime.Name != "" && r.CPUs > 0 && r.Memory == "" {
		p.addf("%s: resources.cpus needs resources.memory when a template names a runtime (%s): egzo cannot tell its kind, and "+
			"Kata's VM does not start without both", subject, runtime.Name)
	}
}

// checkRuntime checks the form of a runtime a template or the jobs section names. Whether the engine has it is the start's to
// find out. where is the subject of the message: `agent "coder"` or `jobs`.
func checkRuntime(where string, r *Runtime, p *problems) {
	if r == nil {
		return
	}
	if r.Name == "" || strings.ContainsAny(r.Name, " \t\n/") {
		p.addf("%s: runtime needs the name of one of the engine's runtimes, as `docker info` lists them (like kata)", where)
	}
	if r.Disk != "" {
		if bytes, err := units.RAMInBytes(r.Disk); err != nil || bytes <= 0 {
			p.addf("%s: runtime disk %q is not a size like 8GB", where, r.Disk)
		}
	}
}

// SecurityOpts are the values security_opt takes: what a Docker daemon needs in an agent's container (#321). Anything else is refused.
var SecurityOpts = []string{"seccomp=unconfined", "apparmor=unconfined", "systempaths=unconfined"}

var capabilityName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// checkSecurity checks cap_add and security_opt, and returns cap_add's names as the engine spells them: upper case, without CAP_
// (Compose and the engine take sys_admin and CAP_SYS_ADMIN too). Whether the kernel knows a capability is the engine's to say.
func checkSecurity(agent string, capAdd, securityOpt []string, p *problems) []string {
	var names []string
	for _, capability := range capAdd {
		name := strings.TrimPrefix(strings.ToUpper(capability), "CAP_")
		if !capabilityName.MatchString(name) {
			p.addf("agent %q: cap_add %q is not a capability name like SYS_ADMIN", agent, capability)
		}
		names = append(names, name)
	}
	for _, option := range securityOpt {
		if !slices.Contains(SecurityOpts, option) {
			p.addf("agent %q: security_opt %q: egzo takes only these of Compose's security_opt values: %s (under any runtime: under runc they are as good as root on the host)",
				agent, option, strings.Join(SecurityOpts, ", "))
		}
	}
	return names
}

// MaxPromptBytes is the largest prompt file: the text goes into the published template and an environment variable.
const MaxPromptBytes = 64 * 1024

// Resolve validates the file and returns the resolved project plus non-fatal warnings. dir is the
// project directory, name the already resolved project name.
func Resolve(file *File, name, dir string) (*Resolved, []string, error) {
	p := &problems{}

	if file.Version != 0 && file.Version != 1 {
		p.addf("unsupported version %d (this egzo understands version 1)", file.Version)
	}
	checkVaults(file.Vaults, p)
	checkNames(file, p)

	egress, secrets := resolveEgress(file, p)
	checkSecretKey(file, secrets, p)
	resolved := &Resolved{
		Name:       name,
		SecretKey:  file.SecretKey,
		Secrets:    secrets,
		Vaults:     map[string]ResolvedVault{},
		Workspaces: resolveWorkspaces(file, p),
		Agents:     map[string]ResolvedAgent{},
		Egress:     egress,
	}
	var warnings []string
	resolved.Hub, warnings = resolveHub(file.Hub, dir, p)
	resolved.LocalPorts = resolveLocalPorts(file.LocalPorts, p)
	resolved.FeaturesOff = resolveFeaturesOff(file.Features.Off, p)
	resolved.Jobs = resolveJobs(file, dir, egress, secrets, p)
	if file.Proxy.Image != "" || file.Proxy.Upstream != nil {
		resolved.Proxy = &ResolvedProxy{Image: file.Proxy.Image, Upstream: resolveUpstream(file.Proxy.Upstream, dir, p)}
	}
	for vault, definition := range file.Vaults {
		resolved.Vaults[vault] = ResolvedVault{Backend: definition.Backend, Secrets: []string{}}
	}
	for _, secret := range secrets {
		// The built-in env vault is listed only when something refers to it.
		vault := resolved.Vaults[secret.Vault]
		vault.Backend = secret.Backend
		vault.Secrets = append(vault.Secrets, secret.Name)
		resolved.Vaults[secret.Vault] = vault
	}

	refs := agentRefs(file, p)
	agentNames := make([]string, 0, len(file.Agents))
	for agentName := range file.Agents {
		agentNames = append(agentNames, agentName)
	}
	sort.Strings(agentNames)

	for _, vault := range resolved.Vaults {
		sort.Strings(vault.Secrets)
	}
	for _, agentName := range agentNames {
		agent := file.Agents[agentName]
		resolvedAgent, agentWarnings := resolveAgent(file, agentName, agent, dir, resolved, refs, p)
		resolved.Agents[agentName] = resolvedAgent
		warnings = append(warnings, agentWarnings...)
	}

	if err := p.err(); err != nil {
		return nil, nil, err
	}
	return resolved, warnings, nil
}

func resolveAgent(
	file *File, name string, agent Agent, dir string, resolved *Resolved, refs map[string][]ref, p *problems,
) (ResolvedAgent, []string) {
	var warnings []string

	switch {
	case agent.Harness == "":
		p.addf("agent %q: harness is required (one of: %s)", name, strings.Join(HarnessNames(), ", "))
	default:
		if _, ok := harnesses[agent.Harness]; !ok {
			p.addf("agent %q: unknown harness %q (one of: %s)", name, agent.Harness, strings.Join(HarnessNames(), ", "))
		}
	}
	if agent.Harness == "custom" && agent.Image == "" && agent.Build == nil {
		p.addf("agent %q: the custom harness needs an image or a build", name)
	}
	container, profile := resolveContainer(fmt.Sprintf("agent %q", name), agent.Container, dir, resolved.Egress, p)
	if agent.Permissions != "" && agent.Permissions != "bypass" && agent.Permissions != "default" {
		p.addf("agent %q: unknown permissions %q (use bypass or default)", name, agent.Permissions)
	}
	checkEnv(name, agent.Env, p)
	if agent.Prompt != "" {
		path := agent.Prompt
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			p.addf("agent %q: prompt %q is not an existing file (%s)", name, agent.Prompt, path)
		} else if info.Size() > MaxPromptBytes {
			p.addf("agent %q: prompt %q is %d bytes, over the limit of 64 KB: the prompt travels in the published template", name, agent.Prompt, info.Size())
		}
	}

	profileName := container.Egress
	if hosts, known := harnesses[agent.Harness]; known && profile != nil {
		for _, host := range hosts {
			if !profile.reaches(host) {
				warnings = append(warnings, fmt.Sprintf(
					"warning: agent %q cannot reach %s with egress profile %q, which %s needs",
					name, host, profileName, agent.Harness))
			}
		}
		if agent.Harness == "codex" && !profile.reaches("chatgpt.com") && !profile.reaches("api.openai.com") {
			warnings = append(warnings, fmt.Sprintf(
				"warning: agent %q cannot reach chatgpt.com or api.openai.com with egress profile %q: codex needs one, the chatgpt service for a ChatGPT sign-in or the openai service for an API key",
				name, profileName))
		}
	}

	if profile != nil {
		for _, serviceName := range sortedServices(profile) {
			if placeholder := profile.Services[serviceName].Placeholder; placeholder != "" {
				if _, set := agent.Env[placeholder]; set {
					p.addf("agent %q: env %s is also the placeholder variable of service %q in egress profile %q", name, placeholder, serviceName, profileName)
				}
			}
		}
	}

	mounts, workdir := resolveMounts(name, agent, resolved.Workspaces, refs, p)
	capAdd := checkSecurity(name, agent.CapAdd, agent.SecurityOpt, p)
	if len(capAdd) > 0 && (agent.DropCapabilities == nil || *agent.DropCapabilities) {
		p.addf("agent %q: cap_add needs drop_capabilities: false: by default the agent is not root and no-new-privileges keeps it from "+
			"becoming root, so added capabilities would never reach it", name)
	}

	permissions := agent.Permissions
	if permissions == "" {
		permissions = "bypass"
	}
	return ResolvedAgent{
		Harness:           agent.Harness,
		ResolvedContainer: container,
		Workdir:           workdir,
		Workspaces:        mounts,
		Model:             agent.Model,
		Prompt:            agent.Prompt,
		Permissions:       permissions,
		Env:               agent.Env,
		Inject:            resolveInject(name, agent, p),
		Ports:             resolvePorts(name, agent.Ports, resolved, p),
		KeepCapabilities:  agent.DropCapabilities != nil && !*agent.DropCapabilities,
		CapAdd:            capAdd,
		SecurityOpt:       agent.SecurityOpt,
		Spawns:            checkSpawns(file, name, agent.Spawns, p),
		Jobs:              checkAgentJobs(file, name, agent.Jobs, p),
	}, warnings
}

// SpawnSelf in a template's spawns: is another instance of the template itself.
const SpawnSelf = "self"

// checkSpawns checks that a template spawns only templates of the project, or itself, each named once.
func checkSpawns(file *File, name string, spawns []string, p *problems) []string {
	seen := map[string]bool{}
	for _, spawned := range spawns {
		if _, ok := file.Agents[spawned]; !ok && spawned != SpawnSelf {
			p.addf("agent %q: spawns %q, which is not a template of this project (use a name under agents: or self)", name, spawned)
		}
		if seen[spawned] {
			p.addf("agent %q: spawns %q twice", name, spawned)
		}
		seen[spawned] = true
	}
	return spawns
}

// checkAgentJobs checks that a template requests only job templates of the project, each named once. A template without jobs:
// requests none.
func checkAgentJobs(file *File, name string, jobs []string, p *problems) []string {
	seen := map[string]bool{}
	for _, job := range jobs {
		if _, ok := file.Jobs[job]; !ok {
			p.addf("agent %q: jobs %q, which is not a job template of this project (use a name under jobs:)", name, job)
		}
		if seen[job] {
			p.addf("agent %q: jobs %q twice", name, job)
		}
		seen[job] = true
	}
	return jobs
}

// resolveBuild applies the defaults of a template's build and checks that its context and Dockerfile exist, the
// Dockerfile inside the context, where the engine reads it.
func resolveBuild(subject string, c Container, dir string, p *problems) *ResolvedBuild {
	if c.Build == nil {
		return nil
	}
	if c.Image != "" {
		p.addf("%s: build and image exclude each other: build makes the image", subject)
	}
	build := &ResolvedBuild{Context: c.Build.Context, Dockerfile: c.Build.Dockerfile, Args: c.Build.Args, Target: c.Build.Target}
	if build.Context == "" {
		build.Context = "."
	}
	if build.Dockerfile == "" {
		build.Dockerfile = "Dockerfile"
	}
	// egzo sets both harness images as build arguments of an agent's build: no build may set them itself.
	for _, set := range []struct{ arg, what string }{
		{HarnessImageArg, "the stock image of the harness"},
		{HarnessDockerImageArg, "the stock image of the harness with Docker inside"},
	} {
		if _, given := build.Args[set.arg]; given {
			p.addf("%s: build argument %s is set by egzo (%s)", subject, set.arg, set.what)
		}
	}
	context := BuildContext(dir, build.Context)
	if info, err := os.Stat(context); err != nil || !info.IsDir() {
		p.addf("%s: build context %q is not an existing directory (%s)", subject, build.Context, context)
		return build
	}
	dockerfile := filepath.Clean(filepath.FromSlash(build.Dockerfile))
	if filepath.IsAbs(dockerfile) || dockerfile == ".." || strings.HasPrefix(dockerfile, ".."+string(filepath.Separator)) {
		p.addf("%s: build dockerfile %q is outside the build context %q: the engine reads it from the context", subject, build.Dockerfile, build.Context)
	} else if info, err := os.Stat(filepath.Join(context, dockerfile)); err != nil || !info.Mode().IsRegular() {
		p.addf("%s: build dockerfile %q is not an existing file in the build context (%s)", subject, build.Dockerfile, filepath.Join(context, dockerfile))
	}
	return build
}

// BuildContext is the directory of a build context, which the file names relative to its own directory.
func BuildContext(dir, context string) string {
	if filepath.IsAbs(context) {
		return filepath.Clean(context)
	}
	return filepath.Join(dir, context)
}

// checkSecretKey declares the project's secret key, when the file names one. That it names one is checked where the
// key is needed (MissingSecretKey): a command that only reads what `up` published, such as spawn, works without it.
func checkSecretKey(file *File, secrets map[string]SecretRef, p *problems) {
	if file.SecretKey != "" {
		if problem, _ := declareSecret(file, secrets, file.SecretKey); problem != "" {
			p.addf("secret_key: %s", problem)
		}
	}
}

// MissingSecretKey is the error of a file that names no secret key, with the command that makes one in the file's own
// vault; "" when it names one. `project check` and everything that reads the key (`up`, `restart proxy`, `rotate-ca`)
// refuse such a file.
func (r *Resolved) MissingSecretKey() string {
	if r.SecretKey != "" {
		return ""
	}
	return "secret_key is required: the secret that seals what egzo keeps at rest (the CA's private key, sign-ins). " + secretKeyHelp(r.Vaults, r.Name)
}

// secretKeyHelp says how to make a secret key in one of vaults, a pass vault if there is one.
func secretKeyHelp(vaults map[string]ResolvedVault, project string) string {
	names := slices.Sorted(maps.Keys(vaults))
	for _, name := range names {
		if vaults[name].Backend == "pass" {
			return fmt.Sprintf("Make one and name it:\n  openssl rand -hex 32 | pass insert --multiline egzo/%s-key\n  secret_key: %s/egzo/%s-key", project, name, project)
		}
	}
	for _, name := range names {
		if vaults[name].Backend == "env" {
			return "Make one, keep it (another key cannot open what the first sealed) and name it:\n  export EGZO_PROJECT_SECRET_KEY=$(openssl rand -hex 32)\n  secret_key: env/EGZO_PROJECT_SECRET_KEY"
		}
	}
	return fmt.Sprintf("Declare a vault and name a key in it:\n  vaults:\n    main: { backend: pass }\n  secret_key: main/egzo/%s-key\nthen make the key:\n  openssl rand -hex 32 | pass insert --multiline egzo/%s-key", project, project)
}

// SecretKeyCommand is the command that makes the secret key ref names, for `project init` to print.
func SecretKeyCommand(backend, name string) string {
	if backend == EnvBackend {
		return fmt.Sprintf("export %s=$(openssl rand -hex 32)", name)
	}
	return fmt.Sprintf("openssl rand -hex 32 | pass insert --multiline %s", name)
}

// resolveUpstream checks proxy.upstream: the CA is a file of certificates and nothing else (its path made absolute, its
// content read again at `up`), a private host one exact host name.
func resolveUpstream(upstream *Upstream, dir string, p *problems) *Upstream {
	if upstream == nil {
		return nil
	}
	resolved := &Upstream{}
	if upstream.CA != "" {
		path := upstream.CA
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		resolved.CA = path
		if _, err := ReadUpstreamCA(path); err != nil {
			p.addf("proxy.upstream.ca: %v", err)
		}
	}
	for _, host := range upstream.PrivateHosts {
		normalized := names.NormalizeHost(host)
		if !names.Host(normalized) || net.ParseIP(normalized) != nil {
			p.addf("proxy.upstream.private_hosts: %q is not one exact host name (no wildcard, address, port or scheme)", host)
			continue
		}
		resolved.PrivateHosts = append(resolved.PrivateHosts, normalized)
	}
	return resolved
}

// resolveHub checks the hub's address. Plain http is allowed, as the hub allows it for a trial, with a warning: nothing then says the
// other side is the hub, and what it asks runs on the project.
func resolveHub(hub *Hub, dir string, p *problems) (*ResolvedHub, []string) {
	if hub == nil {
		return nil, nil
	}
	parsed, err := url.Parse(hub.URL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || strings.Trim(parsed.Path, "/") != "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		p.addf("hub: %q is not an address like https://hub.example.org", hub.URL)
		return nil, nil
	}
	resolved := &ResolvedHub{URL: parsed.Scheme + "://" + parsed.Host}
	if hub.CA != "" {
		resolved.CA = hub.CA
		if !filepath.IsAbs(resolved.CA) {
			resolved.CA = filepath.Join(dir, resolved.CA)
		}
		if _, err := ReadUpstreamCA(resolved.CA); err != nil {
			p.addf("hub.ca: %v", err)
		}
	}
	if parsed.Scheme == "http" {
		return resolved, []string{fmt.Sprintf("warning: hub: %s is plain http: anyone on the way can pose as the hub, and what the hub asks runs on this project", resolved.URL)}
	}
	return resolved, nil
}

// ReadUpstreamCA reads a file of PEM certificates for the proxy to trust upstream. A private key in it, or anything that
// is not a certificate, is an error: the file goes to the proxy whole.
func ReadUpstreamCA(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", path, err)
	}
	rest, count := data, 0
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if strings.Contains(block.Type, "PRIVATE KEY") {
			return nil, fmt.Errorf("%s holds a private key: it must hold certificates only", path)
		}
		if block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("%s holds a %s block: it must hold certificates only", path, block.Type)
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return nil, fmt.Errorf("%s holds a certificate that cannot be read: %w", path, err)
		}
		count++
	}
	if count == 0 || strings.TrimSpace(string(rest)) != "" {
		return nil, fmt.Errorf("%s is not a file of PEM certificates", path)
	}
	return data, nil
}

// EnvVault is the built-in vault every project has and no file declares: env/NAME is the environment variable NAME, or
// the one of the project's .env. Its backend, EnvBackend, is that vault's alone: no declared vault can use it.
const (
	EnvVault   = "env"
	EnvBackend = "env"
)

// vaultBackends are the backends a declared vault can have.
var vaultBackends = []string{"pass"}

func checkVaults(vaults map[string]Vault, p *problems) {
	names := make([]string, 0, len(vaults))
	for name := range vaults {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		vault := vaults[name]
		if strings.Contains(name, "/") {
			p.addf("vault %q: names cannot contain '/'", name)
		}
		switch {
		case name == EnvVault:
			p.addf("vault %q: the name is reserved: env is the built-in vault of the environment, refer to a variable as env/NAME without declaring it", name)
			continue
		case vault.Backend == EnvBackend:
			p.addf("vault %q: there is no env backend to declare: the environment is the built-in vault env, refer to a variable as env/NAME", name)
			continue
		case vault.Backend == "":
			p.addf("vault %q: backend is required (backends: %s)", name, strings.Join(vaultBackends, ", "))
			continue
		case !slices.Contains(vaultBackends, vault.Backend):
			p.addf("vault %q: unknown backend %q (backends: %s)", name, vault.Backend, strings.Join(vaultBackends, ", "))
			continue
		}
	}
}

// secretNameProblem says why name is not a secret name for the backend, or returns "".
func secretNameProblem(backend, name string) string {
	if backend == EnvBackend {
		if !envName.MatchString(name) {
			return "is not an environment variable name (letters, digits and '_', not starting with a digit)"
		}
		return ""
	}
	if strings.HasPrefix(name, "-") {
		return "cannot start with '-' (pass would read it as an option)"
	}
	for _, char := range name {
		if char < 0x20 || char == 0x7f {
			return "cannot contain a control character"
		}
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") {
		return "cannot start or end with '/'"
	}
	for _, segment := range strings.Split(name, "/") {
		switch segment {
		case "":
			return "cannot have an empty segment"
		case ".", "..":
			return "cannot have a '.' or '..' segment"
		}
	}
	return ""
}

var (
	secretValuePatterns = []*regexp.Regexp{
		regexp.MustCompile(`^sk-[A-Za-z0-9_-]{16,}`),
		regexp.MustCompile(`^gh[pousr]_[A-Za-z0-9]{20,}`),
		regexp.MustCompile(`^github_pat_[A-Za-z0-9_]{20,}`),
		regexp.MustCompile(`^xox[abprs]-[A-Za-z0-9-]{10,}`),
		regexp.MustCompile(`^AKIA[0-9A-Z]{16}`),
		regexp.MustCompile(`^AIza[0-9A-Za-z_-]{30,}`),
		regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	}
	sensitiveKey = regexp.MustCompile(`(?i)(token|secret|password|passwd|api[_-]?key|credential)`)
	opaqueValue  = regexp.MustCompile(`^[A-Za-z0-9+/=_.-]{16,}$`)
)

// checkEnv rejects env values that look like secrets: those belong in a vault. The message names
// the variable and never the value.
func checkEnv(agent string, env map[string]string, p *problems) {
	names := make([]string, 0, len(env))
	for key := range env {
		names = append(names, key)
	}
	sort.Strings(names)
	for _, key := range names {
		value := env[key]
		if reservedEnvName(key) {
			p.addf("agent %q: env %s is set by egzo to wire the agent to its sidecars and cannot be overridden", agent, key)
			continue
		}
		looksSecret := sensitiveKey.MatchString(key) && opaqueValue.MatchString(value)
		for _, pattern := range secretValuePatterns {
			looksSecret = looksSecret || pattern.MatchString(value)
		}
		if looksSecret {
			p.addf("agent %q: env %s looks like a secret; put it in a vault and bind it through an egress profile", agent, key)
		}
	}
}

func sortedServices(profile *ResolvedProfile) []string {
	names := serviceKeys(profile)
	sort.Strings(names)
	return names
}
