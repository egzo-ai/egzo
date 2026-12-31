// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package config loads, validates and resolves egzo.yaml.
//
// The raw types mirror the file. Resolve turns them into the fully resolved view that
// `egzo project check --resolved` prints and the rest of egzo works from.
package config

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// File is egzo.yaml as written.
type File struct {
	Version    int              `yaml:"version"`
	Name       *string          `yaml:"name"`
	Hub        *Hub             `yaml:"hub"`
	LocalPorts *LocalPorts      `yaml:"local_ports"`
	Features   Features         `yaml:"features"`
	SecretKey  string           `yaml:"secret_key"`
	Vaults     map[string]Vault `yaml:"vaults"`
	Proxy      Proxy            `yaml:"proxy"`
	// Providers are the accounts at model providers, by a name of the user's own; an agent names the one it uses.
	Providers  map[string]Provider  `yaml:"providers,omitempty"`
	Egress     map[string]Profile   `yaml:"egress"`
	Workspaces map[string]Workspace `yaml:"workspaces"`
	Agents     map[string]Agent     `yaml:"agents"`
	// Jobs are the kinds of one-off privileged job an agent may ask a person to approve, by name, the way Agents are the kinds of
	// agent a spawn makes. An agent's own jobs: lists the names it may request.
	Jobs    map[string]Job `yaml:"jobs,omitempty"`
	Control Control        `yaml:"control"`
}

// Job is one kind of one-off privileged job (#362, #363): the secrets and services a request of it may name, what each is, and how
// the container runs. Nothing here makes an agent privileged: a job runs only when a person approves the request, and one approval
// covers one run.
type Job struct {
	// Secrets and Services are the allowlists, each with a description agents read before they write a job. A secret is named by
	// its full reference (main/deploy-key), which is itself its declaration; a service by a service the job's egress profile
	// declares, with a credential.
	Secrets  map[string]string `yaml:"secrets,omitempty"`
	Services map[string]string `yaml:"services,omitempty"`
	// Image is what a job's container runs; any image, with egzo adding what agents get (CA, proxy settings, /etc/hosts).
	Image string `yaml:"image,omitempty"`
	// Timeout is how long a job may run; 10m when left out.
	Timeout string `yaml:"timeout,omitempty"`
	// Egress is the profile a job's container reaches the network under; default when left out, as for an agent.
	Egress string `yaml:"egress,omitempty"`
	// Runtime is the OCI runtime a job's container runs under, in a template's short and long forms; nil is the engine's default.
	Runtime *Runtime `yaml:"runtime,omitempty"`
	// Resources are the limits of the job's container, as in an agent template: CPUs, memory and processes.
	Resources Resources `yaml:"resources,omitempty"`
}

// Hub is the hub a project links to: its address, or a mapping that also names the CA of its certificate.
type Hub struct {
	URL string `yaml:"url"`
	CA  string `yaml:"ca,omitempty"`
}

// UnmarshalYAML accepts an address or a mapping.
func (h *Hub) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		h.URL = node.Value
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: hub is an address like https://hub.example.org, or an object with url and ca", node.Line)
	}
	type plain Hub
	return node.Decode((*plain)(h))
}

// Features is what the project says of the features of its link to a hub (docs/reference/hub-link.md, "Features").
type Features struct {
	// Off is what the project turns off: its link does not offer them, and refuses their verbs whatever the hub asks.
	Off []string `yaml:"off"`
}

// Switchable is the features of the link a project may turn off: every one but core, which every link needs.
var Switchable = []string{"agent-data", "ahp-preview", "files", "git-identity", "jobs", "messages", "previews", "resources", "terminal"}

// LocalPorts turns on local ports: ports an agent may open on the machine, through a relay. Without it they are off.
type LocalPorts struct {
	// Bind is the IP address the published ports listen on.
	Bind string `yaml:"bind"`
	// Host is the name or address people use to reach the machine; it defaults to Bind, and is required for 0.0.0.0 and ::.
	Host string `yaml:"host,omitempty"`
	// Pool is the range of ports on the machine, LOW-HIGH.
	Pool string `yaml:"pool,omitempty"`
	// MaxExposed is how many local ports may be open at once in the project. A pointer tells 0 from not given.
	MaxExposed *int `yaml:"max_exposed,omitempty"`
}

// Vault is one secret store: a backend and the options that backend takes. Its secrets are declared where they are
// used, by their reference <vault>/<name>; nothing says where a secret is, the backend knows. Options are kept by
// name here and validated strictly by the owning backend.
type Vault struct {
	Backend string            `yaml:"backend"`
	Options map[string]string `yaml:"-"`
}

// UnmarshalYAML decodes a vault's backend and option values; unknown keys, duplicate keys and option types are
// checked by Parse's unknownKeys walk, and each backend validates the options in checkVaults.
func (v *Vault) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: a vault is an object with backend and its options", node.Line)
	}
	options := map[string]string{}
	var backend string
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, raw := node.Content[i], node.Content[i+1]
		value := unalias(raw)
		if key.Value == "backend" {
			if value != nil && value.Kind == yaml.ScalarNode && value.Tag == "!!str" {
				backend = value.Value
			}
			continue
		}
		if value != nil && value.Kind == yaml.ScalarNode && value.Tag == "!!str" {
			options[key.Value] = value.Value
		}
	}
	v.Backend = backend
	v.Options = options
	return nil
}

// Proxy is the infrastructure of the egress sidecar. Policy lives in Egress.
type Proxy struct {
	Image    string    `yaml:"image,omitempty"`
	Upstream *Upstream `yaml:"upstream,omitempty"`
}

// Upstream is what the proxy trusts and may dial on the way out, for services inside a company network: CA, a file of
// PEM certificates added to the system roots for the TLS the proxy makes upstream, and PrivateHosts, the exact host
// names it may reach at a private address. Reaching one still takes a profile that allows it.
type Upstream struct {
	CA           string   `yaml:"ca,omitempty"`
	PrivateHosts []string `yaml:"private_hosts,omitempty"`
}

// Control is the control sidecar's section. It has no settings yet; the key is accepted so a file can
// carry the section the design shows, and a setting that does nothing is rejected rather than ignored.
type Control struct{}

// Profile is a named egress profile.
type Profile struct {
	Allow    []string                `yaml:"allow,omitempty"`
	Services map[string]ServiceEntry `yaml:"services,omitempty"`
	SSH      map[string]SSHServer    `yaml:"ssh,omitempty"`
}

// SSHServer is a server an agent of the profile may ssh to. The proxy holds the key and re-originates the connection;
// the agent only types the name. HostKey is required: there is no trust on first use.
type SSHServer struct {
	Host    string  `yaml:"host"`
	Port    SSHPort `yaml:"port,omitempty"`
	User    string  `yaml:"user"`
	Key     string  `yaml:"key"`
	HostKey string  `yaml:"host_key"`
}

// SSHPort is a port number; zero is "not given" (22).
type SSHPort int

func (p *SSHPort) UnmarshalYAML(node *yaml.Node) error {
	var n int
	if node.Kind != yaml.ScalarNode || node.Tag != "!!int" || node.Decode(&n) != nil || n < 1 || n > 65535 {
		return fmt.Errorf("line %d: ssh port must be a number from 1 to 65535", node.Line)
	}
	*p = SSHPort(n)
	return nil
}

// ServiceEntry is either a secret reference for a service that already resolves (Ref), or an object (Def): with
// hosts, a definition; with extends, a built-in service under another name; without either, a binding of a credential
// to a service that already resolves.
type ServiceEntry struct {
	Ref string
	Def *ServiceDef
}

type ServiceDef struct {
	// Extend names the built-in service this one is, under its own name: its hosts, paths, placeholder and token URLs.
	Extend     string      `yaml:"extends,omitempty"`
	Hosts      []string    `yaml:"hosts"`
	Credential *Credential `yaml:"credential,omitempty"`
	// Paths limits the swap, or an OAuth service's token, to requests whose path starts with one of these prefixes (whole
	// segments). Nil is every path.
	Paths []string `yaml:"paths,omitempty"`
	// Placeholder is the environment variable that holds the agent's stand-in for the secret: random, and the agent's own.
	Placeholder string `yaml:"placeholder,omitempty"`
	// Fields and Headers are the only places the proxy swaps the stand-in: fields of a form or JSON body, and
	// headers, by name. A placeholder service needs one of them.
	Fields  []string `yaml:"fields,omitempty"`
	Headers []string `yaml:"headers,omitempty"`
	// GitCredentialHelper makes egzo configure git's credential helper for the service's hosts, in the agent's environment:
	// it answers with this user name and the agent's stand-in as the password, which git sends as `Authorization: Basic`.
	GitCredentialHelper *GitCredentialHelper `yaml:"git_credential_helper,omitempty"`
	Inspect             bool                 `yaml:"inspect,omitempty"`
}

// GitCredentialHelper is what git's credential helper answers for a service's hosts: Username, and the stand-in as the password.
type GitCredentialHelper struct {
	Username string `yaml:"username"`
}

// The methods of a credential: how the proxy gets what it puts into requests.
const (
	MethodSecret = "secret" // a secret read from a vault at `up`
	MethodOAuth  = "oauth"  // the tokens of a sign-in, captured at the token URL and renewed by the proxy
)

// Credential is how a service gets what the proxy puts into its requests. A string is short for a secret reference.
type Credential struct {
	Method string `yaml:"method,omitempty"`
	// Secret is the <vault>/<secret> of a secret credential.
	Secret string `yaml:"secret,omitempty"`
	// TokenURL is where an OAuth client exchanges a code and refreshes its tokens; RevokeURL where it revokes them.
	TokenURL  string `yaml:"token_url,omitempty"`
	RevokeURL string `yaml:"revoke_url,omitempty"`
	// short is a credential written as a bare string: an empty one is an invalid reference, not a missing secret.
	short bool
}

// UnmarshalYAML accepts a secret reference or a mapping.
func (c *Credential) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		*c = Credential{Method: MethodSecret, Secret: node.Value, short: true}
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: a credential is a secret reference like vault/SECRET, or an object with a method", node.Line)
	}
	type plain Credential
	return node.Decode((*plain)(c))
}

// UnmarshalYAML accepts a string (secret reference) or a mapping (definition). Null and any
// other shape are rejected.
func (e *ServiceEntry) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			return fmt.Errorf("line %d: a service needs a secret reference or a definition, not an empty value", node.Line)
		}
		if node.Tag != "!!str" {
			return fmt.Errorf("line %d: a service must be a secret reference like vault/SECRET, or a definition", node.Line)
		}
		e.Ref = node.Value
		return nil
	case yaml.MappingNode:
		var def ServiceDef
		if err := node.Decode(&def); err != nil {
			return err
		}
		e.Def = &def
		return nil
	}
	return fmt.Errorf("line %d: a service must be a secret reference like vault/SECRET, or a definition", node.Line)
}

// Workspace declares a workspace of the project. Without git or volume it is an empty directory kept in an engine volume;
// with git, a base clone and, per instance, a worktree of it or a clone of its own (Git.Layout), each in a volume; with
// volume, an existing engine volume or a directory of the host, which egzo never changes or removes.
type Workspace struct {
	Git *Git `yaml:"git,omitempty"`
	// Volume is what to mount as this workspace: a path, which starts with '.', '/' or '~', or the name of an existing engine volume.
	Volume string `yaml:"volume,omitempty"`
}

type Git struct {
	URL    string `yaml:"url"`
	Branch string `yaml:"branch,omitempty"`
	// Layout is how each instance gets the repository: a worktree over the base every agent of the workspace mounts (worktree, or
	// left out), or a full clone of its own (clone). Left out, it stays empty, so it changes no template that does not name it.
	Layout string `yaml:"layout,omitempty" json:",omitempty"`
}

// The layouts of a git workspace.
const (
	LayoutWorktree = "worktree"
	LayoutClone    = "clone"
)

// Clone says whether each instance gets a full clone of its own rather than a worktree.
func (g *Git) Clone() bool { return g != nil && g.Layout == LayoutClone }

type Agent struct {
	Harness    string   `yaml:"harness"`
	Image      string   `yaml:"image,omitempty"`
	Build      *Build   `yaml:"build,omitempty"`
	Runtime    *Runtime `yaml:"runtime,omitempty"`
	Workspaces []string `yaml:"workspaces,omitempty"`
	Workdir    string   `yaml:"workdir,omitempty"`
	Egress     string   `yaml:"egress,omitempty"`
	// Provider is the entry of providers: its harness calls the model with. Model is that provider's id of the model, or, without a
	// provider or with one that has no type, whatever the harness takes.
	Provider  ProviderName `yaml:"provider,omitempty"`
	Model     string       `yaml:"model,omitempty"`
	Prompt    string       `yaml:"prompt,omitempty"`
	Resources Resources    `yaml:"resources,omitempty"`
	// Settings go verbatim into the harness's own configuration (see Settings).
	Settings Settings          `yaml:"settings,omitempty"`
	Env      map[string]string `yaml:"env,omitempty"`
	Inject   *AgentInject      `yaml:"inject,omitempty"`
	// Ports are the ports the agent may serve, by name: "5173/http", "5432/tcp" or "5432/udp".
	Ports map[string]string `yaml:"ports,omitempty"`
	// DropCapabilities: egzo drops every capability of the agent's container and sets no-new-privileges (the default, true).
	// false starts it with neither, so a setuid program in its image (sudo) can make the agent root in its container.
	DropCapabilities *bool `yaml:"drop_capabilities,omitempty"`
	// CapAdd and SecurityOpt are Compose's cap_add and security_opt for the agent's container (#321): capabilities added to what it
	// starts with, and the security options in SecurityOpts. They weaken its isolation: meant for a VM runtime such as Kata, where they
	// stay in the guest; under runc they are root on the host. egzo trusts the file.
	CapAdd      []string `yaml:"cap_add,omitempty"`
	SecurityOpt []string `yaml:"security_opt,omitempty"`
	// Spawns are the templates the agent's instances may spawn: names of templates, or self for another instance of its own.
	Spawns []string `yaml:"spawns,omitempty"`
	// Jobs are the job templates its instances may request: names under jobs:. Without it its agents cannot request a job.
	Jobs []string `yaml:"jobs,omitempty"`
}

// Build is an image `up` builds from a Dockerfile, in Compose's terms. The context is relative to the project
// file, the Dockerfile to the context.
type Build struct {
	Context    string            `yaml:"context,omitempty"`
	Dockerfile string            `yaml:"dockerfile,omitempty"`
	Args       map[string]string `yaml:"args,omitempty"`
	Target     string            `yaml:"target,omitempty"`
}

// UnmarshalYAML accepts a string (the context, Compose's short form) or a mapping.
func (b *Build) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag != "!!str" {
			return fmt.Errorf("line %d: build must be a context directory like ./agent, or a mapping", node.Line)
		}
		*b = Build{Context: node.Value}
		return nil
	case yaml.MappingNode:
		type plain Build
		return node.Decode((*plain)(b))
	}
	return fmt.Errorf("line %d: build must be a context directory like ./agent, or a mapping", node.Line)
}

// Runtime is the OCI runtime a template's instances run under, by the name the engine knows it by (`docker info`), and
// settings for that kind of runtime. egzo's own containers always run under the engine's default.
type Runtime struct {
	Name string `yaml:"name" json:"name"`
	// Disk is the size of the disk images of an instance's own volumes, for Kata, with no effect under another runtime (#318).
	Disk string `yaml:"disk,omitempty" json:"disk,omitempty"`
}

// UnmarshalYAML accepts a string (the runtime's name) or a mapping, like build.
func (r *Runtime) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag != "!!str" {
			break
		}
		*r = Runtime{Name: node.Value}
		return nil
	case yaml.MappingNode:
		type plain Runtime
		return node.Decode((*plain)(r))
	}
	return fmt.Errorf("line %d: runtime must be the name of one of the engine's runtimes like kata, or a mapping", node.Line)
}

// AgentInject tunes how queued messages are typed into the agent's terminal.
type AgentInject struct {
	HumanQuiet string `yaml:"human_quiet,omitempty"`
	AckTimeout string `yaml:"ack_timeout,omitempty"`
	IdleSignal string `yaml:"idle_signal,omitempty"`
	Quiescence string `yaml:"quiescence,omitempty"`
}

// DefaultPids is the process limit an agent or job gets when its template sets no resources.pids. A job resolves it into the
// approved request before hashing, so what the approver sees is what the container applies.
const DefaultPids int64 = 4096

type Resources struct {
	CPUs   float64 `yaml:"cpus,omitempty" json:"cpus,omitempty"`
	Memory string  `yaml:"memory,omitempty" json:"memory,omitempty"`
	// Pids caps the processes and threads of the container; DefaultPids applies when it is left out.
	Pids int64 `yaml:"pids,omitempty" json:"pids,omitempty"`
}
