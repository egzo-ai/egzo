// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package stack reconciles a resolved project with what runs on the engine: it computes the
// desired resources, compares them with the labelled resources that exist, and applies the
// difference. It keeps no state: the engine is the source of truth.
package stack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/docker/go-units"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/gitident"
	"github.com/egzo-ai/egzo/internal/harness"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/names"
)

// revision is bumped when how egzo creates resources changes, so existing projects converge.
const revision = 1

const (
	controlService = "control"
	proxyService   = "proxy"
	linkService    = "link"
	controlState   = "/state"
	caPrivateDir   = "/ca-private"
	caPublicDir    = "/ca-pub"
	caAgentDir     = "/etc/egzo/ca"
	proxyPort      = "3128"

	kindControl = "control"
	kindProxy   = "proxy"
	kindLink    = "link"
	kindAgent   = "agent"
	kindRelay   = "relay"
	// kindJob is a job's throwaway container and its network (#366): made for one run, removed at its end, and removed by `up`
	// and `down` when one was left behind.
	kindJob = "job"

	// localPortsService names the project's network for local ports: the relays of its instances share it, so a project uses one address pool.
	localPortsService = "local-ports"
)

type NetworkSpec struct {
	Name     string
	Internal bool
	Identity engine.Identity `json:"-"`
}

type VolumeSpec struct {
	Name     string
	Identity engine.Identity `json:"-"`
}

// MountSpec is a volume (Source is the volume name) or a host directory (Source is the path).
type MountSpec struct {
	Bind     bool
	Source   string
	Target   string
	ReadOnly bool
	// Create makes the engine create a host directory that is not there.
	Create bool `json:",omitempty"`
	// NoCopy mounts a volume without copying the image's files into an empty one (an existing engine volume).
	NoCopy bool `json:",omitempty"`
}

type ContainerSpec struct {
	Name  string
	Image string
	Cmd   []string
	User  string
	// OwnedVolumes are volumes the container writes as User: the engine creates volumes owned by
	// root and agents do not run as root, so they are handed over once the container exists.
	OwnedVolumes []string
	Env          []string
	Mounts       []MountSpec
	Tmpfs        map[string]string
	// Restart is the engine's restart policy; empty leaves the container down when it stops.
	Restart     string `json:",omitempty"`
	Network     string
	WorkingDir  string
	Harness     string
	NanoCPUs    int64
	Memory      int64
	Healthcheck []string
	// PidsLimit caps processes and threads; MemorySwap equals Memory when a memory limit is set, so
	// swap does not double it.
	PidsLimit  int64
	MemorySwap int64
	// Publish lists the ports published on the host. Each needs its exact host port: an engine given a range would choose again at each start.
	Publish []PublishedPort `json:",omitempty"`
	// ExtraNetwork is a second network the container joins before it starts. The first network is the one that decides where published
	// ports are reached: an internal network there loses them without a word.
	ExtraNetwork string `json:",omitempty"`
	// Agents run under an init process that reaps children and forwards signals.
	Init bool
	// Hardened sidecars get a read-only root filesystem. Agents need a writable one.
	ReadonlyRootfs bool
	// KeepCapabilities starts the container without dropping its capabilities and without no-new-privileges
	// (drop_capabilities: false, config.ResolvedAgent.KeepCapabilities). Every sidecar drops them.
	KeepCapabilities bool `json:",omitempty"`
	// CapAdd and SecurityOpt are an agent's cap_add and security_opt (config.ResolvedAgent); no sidecar or helper has any.
	CapAdd      []string `json:",omitempty"`
	SecurityOpt []string `json:",omitempty"`
	// Runtime is the OCI runtime the template names (config.ResolvedAgent.Runtime); empty is the engine's default, which
	// every container of egzo's own runs under.
	Runtime string `json:",omitempty"`
	// Sysctls are the namespaced kernel settings the container starts with (sidecarSysctls for every sidecar).
	Sysctls map[string]string `json:",omitempty"`
	// ExtraHosts are extra /etc/hosts lines (NAME:IP) a container gets, besides the sidecar hosts agents and jobs get. The engine
	// resolves the special IP host-gateway to the address of the host the engine runs on (Docker), so a link can dial a hub whose
	// address is localhost.
	ExtraHosts []string `json:",omitempty"`
	// Entrypoint replaces the image's entrypoint when SetEntrypoint is true (a job runs egzo's helper, then the bundle's command,
	// and not whatever the image would have started). An empty Entrypoint with SetEntrypoint clears it.
	Entrypoint    []string        `json:",omitempty"`
	SetEntrypoint bool            `json:",omitempty"`
	Identity      engine.Identity `json:"-"`
}

// PublishedPort is a port of the container published on a host address.
type PublishedPort struct {
	Port     int
	Protocol string // tcp or udp
	HostIP   string
	HostPort int
}

// Attachment joins a sidecar to agent networks under an alias. It is not part of the sidecar's
// definition: instances come and go without recreating the sidecar.
type Attachment struct {
	Container string
	Alias     string
	Networks  []string
}

// Desired is everything a project should consist of.
type Desired struct {
	Link        string // the link sidecar's container, when the project names a hub
	Networks    []NetworkSpec
	Volumes     []VolumeSpec
	Containers  []ContainerSpec
	Attachments []Attachment
	Control     string
	Proxy       string // empty when the project has no agents
	// PrepImage runs the short-lived prep containers (git, volume ownership).
	PrepImage string
	// ImageIDs is the image each container's image name stands for on the engine now, when it is there (ResolveImages): a container made
	// from another image of the same name is made again.
	ImageIDs map[string]string
}

// RelayInput is what is decided when an instance is spawned: the host port of each declared port.
type RelayInput struct {
	Outside map[string]int
}

// Inputs are what Desire needs besides the resolved project.
type Inputs struct {
	// LinkSocket is the engine's socket, for the link of a project that names a hub.
	LinkSocket LinkSocket
	// Image is the all-in-one egzo image that runs every sidecar role.
	Image string
	// Tokens maps each instance to the token that identifies it to the proxy and control.
	Tokens map[string]string
	// User is the "uid:gid" agents run as, so what they write on the host is the invoking user's.
	// Empty leaves it to the image (Podman maps users itself).
	User string
	// HarnessPrefix is the start of a harness image's name, ending in "egzo-harness-".
	HarnessPrefix string
	// Prompts maps each agent that has a prompt file to its text (see ReadPrompts).
	Prompts map[string]string
	// Instances are the names of the instances that exist: the sidecars are attached to their networks.
	Instances []string
	// StandIns maps each instance to the variables of its placeholder services and its stand-ins (not secrets: they work
	// only through the proxy, for this agent), with git's credential helper when it has one (standInEnv).
	StandIns map[string]map[string]string
	// Relay maps an instance to what its relay needs besides its template; an instance without an entry has no relay.
	Relay map[string]RelayInput
	// SignIns maps each instance to the variables that carry the stand-ins of its sign-ins (not secrets: they only work
	// through the proxy), for the harness to write where its client keeps its tokens.
	SignIns map[string]map[string]string
	// UpstreamProxy is the HTTP proxy the proxy sidecar reaches the outside through (EGZO_UPSTREAM_PROXY).
	UpstreamProxy string
	// UpstreamResolves is EGZO_UPSTREAM_RESOLVES: the upstream proxy resolves destination names itself.
	UpstreamResolves string
	// LinkHostGateway is whether the engine resolves the special ExtraHosts IP host-gateway to the host the engine runs on (Docker).
	// It lets a project whose hub is named localhost reach the host from the link's container.
	LinkHostGateway bool
}

// The proxy and link keep their sockets in a tmpfs at /run/egzo, under a tmpfs of their own at /run. Both are for
// sysbox: on a read-only root it mounts a root-owned /run (mode 755) after the container's own mounts unless one is at
// exactly /run, which would hide /run/egzo; and it gives a tmpfs mounted on a directory the image already has that
// directory's mode, ignoring mode=, so under sysbox /run is 755 whatever it asks. /run/egzo is in no image.
// (sysbox-runc: cfgSyscontMountsReadOnly, and the tmpfs case of mountToRootfs.)
//
// The sidecars' tmpfs mounts carry no uid or gid but an explicit mode 1777, which the sidecar's user can write, because Podman refuses the uid option ("unknown mount option uid=...") on rootless hosts. The sidecar user is the only one in the container.
//
// The sidecars run as an unprivileged user and are limited in memory and processes: they parse what
// agents send them, and a compromise or a runaway must stay small. Agents get a generous process limit,
// because a fork bomb in one must not take the host.
const (
	sidecarUser       = "65532:65532"
	sidecarTmpfs      = "rw,noexec,nosuid,size=16m,mode=1777"
	controlMemory     = 512 << 20
	controlPids       = 512
	proxyMemory       = 1 << 30
	proxyPids         = 2048
	defaultAgentPids  = config.DefaultPids
	sidecarTmpfsState = "rw,nosuid,size=1m,mode=1777"
	sidecarTmpfsRun   = "rw,noexec,nosuid,size=64k,mode=1777"
)

// sidecarSysctls turns IP forwarding off in a sidecar. The proxy, the control sidecar and a relay are each on an agent's internal network
// and on one of their own, and a new network namespace forwards IPv4 by default: an agent that may send raw frames (root in a template
// that keeps its capabilities, or sysbox) would address one to the sidecar's MAC address for a destination on its other network, the
// egress network's host or LAN among them, and the sidecar would pass it on. IPv6 is left alone: no egzo network has IPv6, a new
// namespace does not forward it, and a host booted with ipv6.disable=1 has no such setting, where asking for it fails the container.
// Under gVisor the setting holds in gVisor's own network stack; with --network=host the container's kernel namespace keeps its own
// (docs/gvisor.md).
func sidecarSysctls() map[string]string {
	return map[string]string{"net.ipv4.ip_forward": "0"}
}

// ReadPrompts reads the prompt file of every agent that has one. The text travels in the published template and
// reaches the agent in EGZO_PROMPT, so nothing of the host is mounted and a spawn needs no file. A prompt that cannot
// be read is an error.
func ReadPrompts(project *config.Resolved, dir string) (map[string]string, error) {
	prompts := map[string]string{}
	for name, agent := range project.Agents {
		if agent.Prompt == "" {
			continue
		}
		path := agent.Prompt
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("agent %q: cannot read its prompt: %w", name, err)
		}
		if len(data) > config.MaxPromptBytes {
			return nil, fmt.Errorf("agent %q: its prompt is %d bytes, over the limit of 64 KB", name, len(data))
		}
		prompts[name] = string(data)
	}
	return prompts, nil
}

// DefaultHarnessPrefix is where harness images are published.
const DefaultHarnessPrefix = "ghcr.io/egzo-ai/egzo-harness-"

// Desire computes the desired resources of a project.
func Desire(project *config.Resolved, dir string, in Inputs) (Desired, error) {
	identity := func(service, kind string) engine.Identity {
		return engine.Identity{Project: project.Name, Service: service, Kind: kind, ProjectDir: dir}
	}
	var desired Desired
	desired.PrepImage = in.Image

	controlNetwork := NetworkSpec{Name: project.Name + "_control", Internal: true, Identity: identity(controlService, kindControl)}
	controlVolume := VolumeSpec{Name: project.Name + "_control", Identity: identity(controlService, kindControl)}
	control := ContainerSpec{
		Name:           project.Name + "-control-1",
		Image:          in.Image,
		Cmd:            []string{"/egzo", "control"},
		User:           sidecarUser,
		OwnedVolumes:   []string{controlVolume.Name},
		Memory:         controlMemory,
		MemorySwap:     controlMemory,
		PidsLimit:      controlPids,
		Env:            []string{"EGZO_PROJECT=" + project.Name},
		Mounts:         []MountSpec{{Source: controlVolume.Name, Target: controlState}},
		Tmpfs:          map[string]string{"/tmp": sidecarTmpfs},
		Network:        controlNetwork.Name,
		Healthcheck:    []string{"/egzo", "control", "--healthcheck"},
		ReadonlyRootfs: true,
		Sysctls:        sidecarSysctls(),
		Identity:       identity(controlService, kindControl),
	}
	if project.LocalPorts != nil {
		// control enforces the bound, so changing it takes an `up`
		control.Env = append(control.Env, fmt.Sprintf("EGZO_LOCAL_MAX_EXPOSED=%d", project.LocalPorts.MaxExposed))
	}
	desired.Control = control.Name

	volumes := []VolumeSpec{controlVolume}

	networks := []NetworkSpec{controlNetwork}
	containers := []ContainerSpec{control}
	agentNames := sortedKeys(project.Agents)

	// The sidecars join the network of every instance. The instances are spawned, not declared: the
	// attachments only keep the ones that exist when a sidecar is created again.
	var instanceNetworks []string
	for _, name := range in.Instances {
		instanceNetworks = append(instanceNetworks, project.Name+"_"+name)
	}
	desired.Attachments = []Attachment{{Container: control.Name, Alias: "control", Networks: instanceNetworks}}

	if len(agentNames) > 0 {
		egress := NetworkSpec{Name: project.Name + "_egress", Identity: identity(proxyService, kindProxy)}
		caPrivate := VolumeSpec{Name: project.Name + "_ca-private", Identity: identity(proxyService, kindProxy)}
		caPublic := VolumeSpec{Name: project.Name + "_ca", Identity: identity(proxyService, kindProxy)}
		proxyImage := in.Image
		if project.Proxy != nil && project.Proxy.Image != "" {
			proxyImage = project.Proxy.Image
		}
		proxy := ContainerSpec{
			Name:  project.Name + "-proxy-1",
			Image: proxyImage,
			Cmd:   []string{"/egzo", "proxy", "serve"},
			Mounts: []MountSpec{
				{Source: caPrivate.Name, Target: caPrivateDir},
				{Source: caPublic.Name, Target: caPublicDir},
			},
			User:           sidecarUser,
			OwnedVolumes:   []string{caPrivate.Name, caPublic.Name},
			Memory:         proxyMemory,
			MemorySwap:     proxyMemory,
			PidsLimit:      proxyPids,
			Tmpfs:          map[string]string{"/tmp": sidecarTmpfs, "/run": sidecarTmpfsRun, "/run/egzo": sidecarTmpfsState},
			Network:        egress.Name,
			Healthcheck:    []string{"/egzo", "proxy", "healthcheck"},
			ReadonlyRootfs: true,
			Sysctls:        sidecarSysctls(),
			Identity:       identity(proxyService, kindProxy),
		}
		if in.UpstreamProxy != "" {
			proxy.Env = append(proxy.Env, "EGZO_UPSTREAM_PROXY="+in.UpstreamProxy)
		}
		if in.UpstreamResolves != "" {
			proxy.Env = append(proxy.Env, "EGZO_UPSTREAM_RESOLVES="+in.UpstreamResolves)
		}
		sort.Strings(proxy.Env)
		networks = append(networks, egress)
		volumes = append(volumes, caPrivate, caPublic)
		containers = append(containers, proxy)
		desired.Proxy = proxy.Name
		desired.Attachments = append(desired.Attachments, Attachment{Container: proxy.Name, Alias: "proxy", Networks: instanceNetworks})
	}

	if project.LocalPorts != nil {
		// not internal: the relays of the project's instances are reached from the machine through it
		networks = append(networks, NetworkSpec{Name: LocalPortsNetwork(project.Name), Identity: identity(localPortsService, kindRelay)})
	}

	if project.Hub != nil {
		network, volume, link, err := desireLink(project, in, identity(linkService, kindLink))
		if err != nil {
			return Desired{}, err
		}
		networks, volumes, containers = append(networks, network), append(volumes, volume), append(containers, link)
		desired.Link = link.Name
	}

	for i := range networks {
		networks[i].Identity.ConfigHash = hash(networks[i])
	}
	for i := range volumes {
		volumes[i].Identity.ConfigHash = hash(volumes[i])
	}
	for i := range containers {
		containers[i].Identity.ConfigHash = containerHash(containers[i])
	}
	desired.Networks, desired.Volumes, desired.Containers = networks, volumes, containers
	return desired, nil
}

// LocalPortsNetwork is the network the relays of a project share.
func LocalPortsNetwork(project string) string { return project + "_local_ports" }

// RelayContainer is the name of an instance's relay.
func RelayContainer(project, instance string) string { return project + "-" + instance + "-relay-1" }

// InstanceContainer is the name of an instance's container.
func InstanceContainer(project, instance string) string { return project + "-" + instance }

// InstanceNetwork is the name of an instance's network.
func InstanceNetwork(project, instance string) string { return project + "_" + instance }

// InstanceIdentity says where an instance came from.
type InstanceIdentity struct {
	// ID is the instance's own id (see NewInstanceID).
	ID           string
	Template     string
	Actor        string
	Principal    string // see SpawnRequest.Principal: on the container only
	TemplateHash string
	// StarterName and Unattended are what the agent is told of who started it and how (see SpawnRequest).
	StarterName string
	Unattended  bool
	// AHP is AHP mode, chosen at spawn (see SpawnRequest).
	AHP bool
	// GitIdentity is the commit identity fixed at spawn, nil when none (see SpawnRequest).
	GitIdentity *gitident.Identity
}

// DesireInstance computes the resources of one instance: its network, its home volume, its container,
// and the attachments of the sidecars to its network. view is the project with the instance as an
// agent (see Published.View); name is the instance's key in it.
func DesireInstance(view *config.Resolved, dir string, in Inputs, name string, from InstanceIdentity) (Desired, error) {
	identity := func(kind string) engine.Identity {
		return engine.Identity{
			Project: view.Name, Service: from.Template, Kind: kind, ProjectDir: dir,
			Instance: name, Actor: from.Actor, TemplateHash: from.TemplateHash,
		}
	}
	// The container and the network are this instance's alone; the home volume can be taken up by the next instance of the name.
	own := func(kind string) engine.Identity {
		id := identity(kind)
		id.InstanceID = from.ID
		return id
	}
	agent, ok := view.Agents[name]
	if !ok {
		return Desired{}, fmt.Errorf("no instance %q in the project view", name)
	}
	desired := Desired{PrepImage: in.Image, Control: view.Name + "-control-1"}
	network := NetworkSpec{Name: InstanceNetwork(view.Name, name), Internal: true, Identity: own(kindAgent)}
	spec, err := agentContainer(view, dir, name, agent, network.Name, in, own(kindAgent))
	if err != nil {
		return desired, err
	}
	spec.Env = append(spec.Env, starterEnv(from)...)
	if from.Principal != "" {
		spec.Identity.Extra[engine.LabelPrincipal] = from.Principal
	}
	if from.AHP {
		spec.Env = append(spec.Env, harness.AHPEnv+"=1")
		spec.Identity.Extra[engine.LabelAgentAHP] = "1"
	}
	if from.GitIdentity != nil {
		spec.Identity.Extra[engine.LabelAgentGitName] = from.GitIdentity.Name
		spec.Identity.Extra[engine.LabelAgentGitEmail] = from.GitIdentity.Email
		if from.GitIdentity.CoAuthor {
			spec.Identity.Extra[engine.LabelAgentGitCoAuthor] = "1"
		}
	}
	sort.Strings(spec.Env) // the config hash takes it in order
	desired.Networks = []NetworkSpec{network}
	desired.Containers = []ContainerSpec{spec}
	if relay, ok := in.Relay[name]; ok {
		if view.LocalPorts == nil {
			return desired, fmt.Errorf("instance %q has a relay but the project has no local ports", name)
		}
		desired.Containers = append(desired.Containers, relayContainer(view, name, agent, network.Name, in, relay, own(kindRelay)))
	}
	if hasHome(agent) {
		desired.Volumes = []VolumeSpec{{Name: homeVolume(view.Name, name), Identity: identity(kindAgent)}}
	}
	desired.Attachments = []Attachment{{Container: desired.Control, Alias: "control", Networks: []string{network.Name}}}
	if len(view.Agents) > 0 {
		desired.Proxy = view.Name + "-proxy-1"
		desired.Attachments = append(desired.Attachments, Attachment{Container: desired.Proxy, Alias: "proxy", Networks: []string{network.Name}})
	}
	for i := range desired.Networks {
		desired.Networks[i].Identity.ConfigHash = hash(desired.Networks[i])
	}
	for i := range desired.Volumes {
		desired.Volumes[i].Identity.ConfigHash = hash(desired.Volumes[i])
	}
	for i := range desired.Containers {
		desired.Containers[i].Identity.ConfigHash = containerHash(desired.Containers[i])
	}
	return desired, nil
}

const (
	relayMemory = 64 << 20
	relayPids   = 64
)

// relayContainer is the relay of an instance. It holds the instance's own token, which it shows to the control sidecar to ask what is open,
// and no secret of the project, no engine socket and no volume. It is first on the project's network for local ports, where the published
// ports are reached, and joins the agent's network before it starts.
func relayContainer(
	project *config.Resolved, name string, agent config.ResolvedAgent, instanceNetwork string, in Inputs, relay RelayInput, identity engine.Identity,
) ContainerSpec {
	var ports []relayPort
	var published []PublishedPort
	for _, portName := range sortedKeys(agent.Ports) {
		port := agent.Ports[portName]
		ports = append(ports, relayPort{Name: portName, Port: port.Port, Protocol: port.Protocol})
		protocol := port.Protocol
		if protocol == config.ProtocolHTTP {
			protocol = config.ProtocolTCP
		}
		published = append(published, PublishedPort{Port: port.Port, Protocol: protocol, HostIP: project.LocalPorts.Bind, HostPort: relay.Outside[portName]})
	}
	encoded, _ := json.Marshal(ports)
	env := []string{
		"EGZO_PROJECT=" + project.Name,
		"EGZO_AGENT=" + identity.InstanceID,
		"EGZO_AGENT_NAME=" + name,
		"EGZO_CONTROL_URL=http://control:7777",
		"EGZO_TOKEN=" + in.Tokens[name],
		"EGZO_RELAY_TARGET=" + InstanceContainer(project.Name, name),
		"EGZO_RELAY_PORTS=" + string(encoded),
	}
	return ContainerSpec{
		Name:           RelayContainer(project.Name, name),
		Image:          in.Image,
		Cmd:            []string{"/egzo", "relay"},
		User:           sidecarUser,
		Env:            env,
		Memory:         relayMemory,
		MemorySwap:     relayMemory,
		PidsLimit:      relayPids,
		Restart:        "unless-stopped",
		Network:        LocalPortsNetwork(project.Name),
		ExtraNetwork:   instanceNetwork,
		Publish:        published,
		ReadonlyRootfs: true,
		Sysctls:        sidecarSysctls(),
		Identity:       identity,
	}
}

// relayPort is a declared port as the relay reads it (see relay.Port).
type relayPort struct {
	Name     string `json:"name"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
}

// agentTmpfs is /tmp and /var/tmp of every agent, whatever its runtime. Under Kata a root file system reaches the guest over
// virtio-fs: slow on the small files builds write there, and its pages live in the host's /dev/shm, which a build in /tmp can
// fill until the VM freezes. A tmpfs is the agent's own memory there, and the same on every runtime. Programs run from it (go
// test, compilers): exec is explicit, as engines and runtimes differ in what they add to a tmpfs that does not say (Docker's own
// default is noexec, and gVisor and Kata applied it). Its size is agentTmpfsSize.
const agentTmpfs = "rw,exec,nosuid,nodev,mode=1777"

// applyResources sets a container's limits from r: CPU, memory with swap counted once, pids, and /tmp and /var/tmp sized from
// the memory limit. subject names the agent or job in an error.
func (s *ContainerSpec) applyResources(subject string, r config.Resources) error {
	if r.CPUs > 0 {
		s.NanoCPUs = int64(r.CPUs * 1e9)
	}
	if r.Memory != "" {
		memory, err := units.RAMInBytes(r.Memory)
		if err != nil {
			return fmt.Errorf("%s: invalid memory %q: %w", subject, r.Memory, err)
		}
		if memory > 0 {
			s.Memory = memory
			s.MemorySwap = memory
		}
	}
	if r.Pids > 0 {
		s.PidsLimit = r.Pids
	}
	tmpfs := agentTmpfsSize(s.Memory)
	s.Tmpfs = map[string]string{"/tmp": tmpfs, "/var/tmp": tmpfs}
	return nil
}

// agentTmpfsSize is the size option of an agent's /tmp and /var/tmp: half its memory limit, so what it may hold means the same on
// every runtime (its pages count toward the limit under runc; under Kata the limit is the guest's memory). Without a limit there
// is no option, and the kernel gives half the memory of what mounts it: the host's, or the guest's.
func agentTmpfsSize(memory int64) string {
	if memory <= 0 {
		return agentTmpfs
	}
	return fmt.Sprintf("%s,size=%d", agentTmpfs, memory/2)
}

// homeDir is where a harness image keeps its home. It is a volume, so the harness's own state, such
// as conversations to resume, outlives recreating the agent.
const homeDir = "/home/agent"

// hasHome says whether an agent gets a home volume at homeDir. A custom harness image brings its own home, and egzo does not
// put one there, unless the agent lists workspaces: they live in the home, so it must be a volume of its own.
func hasHome(agent config.ResolvedAgent) bool {
	return agent.Harness != "custom" || len(agent.Workspaces) > 0
}

func homeVolume(project, agent string) string { return project + "_" + agent + "-home" }

func agentContainer(
	project *config.Resolved, dir, name string, agent config.ResolvedAgent, network string, in Inputs, identity engine.Identity,
) (ContainerSpec, error) {
	token := in.Tokens[name]
	spec := ContainerSpec{
		Name:       InstanceContainer(project.Name, name),
		Image:      agentImage(agent, in.HarnessPrefix),
		User:       in.User,
		Network:    network,
		WorkingDir: agent.Workdir,
		Harness:    agent.Harness,
		Init:       true,
		Identity:   identity,

		PidsLimit:        defaultAgentPids,
		KeepCapabilities: agent.KeepCapabilities,
		CapAdd:           agent.CapAdd,
		SecurityOpt:      agent.SecurityOpt,
	}
	if agent.Runtime != nil {
		spec.Runtime = agent.Runtime.Name
	}

	// Agents reach the world only through the proxy and trust only the project CA on top of the
	// usual roots. The token identifies the agent to the proxy; it is not a provider secret.
	env := proxyEnv(project.Name, identity.InstanceID, token)
	env["EGZO_PROJECT"] = project.Name
	env["EGZO_AGENT"] = identity.InstanceID
	env["EGZO_AGENT_NAME"] = name
	env["EGZO_CONTROL_URL"] = "http://control:7777"
	env["EGZO_TOKEN"] = token
	env["EGZO_HARNESS"] = agent.Harness
	env["EGZO_TEMPLATE"] = identity.Service
	env["EGZO_HUMAN_QUIET"] = agent.Inject.HumanQuiet
	env["EGZO_ACK_TIMEOUT"] = agent.Inject.AckTimeout
	env["EGZO_IDLE_SIGNAL"] = agent.Inject.IdleSignal
	env["EGZO_QUIESCENCE"] = agent.Inject.Quiescence
	if agent.Model != "" {
		env["EGZO_MODEL"] = agent.Model
	}
	if integration, ok := harness.For(agent.Harness); ok {
		for key, value := range integration.ContainerEnv() {
			env[key] = value
		}
	}
	for key, value := range agent.Env {
		env[key] = value
	}
	for key, value := range in.StandIns[name] {
		env[key] = value
	}
	for key, value := range in.SignIns[name] {
		env[key] = value
	}
	if prompt := in.Prompts[name]; prompt != "" {
		env["EGZO_PROMPT"] = prompt
	}
	if len(agent.Settings) > 0 {
		encoded, err := json.Marshal(agent.Settings)
		if err != nil {
			return spec, fmt.Errorf("agent %q: settings: %w", name, err)
		}
		env[harness.SettingsEnv] = string(encoded)
	}
	home := hasHome(agent)
	filesPage := project.Hub != nil && !hublink.TurnedOff(project.FeaturesOff, hublink.FeatureFiles)
	files, err := json.Marshal(harness.Files{Home: &home, Hub: &filesPage})
	if err != nil {
		return spec, fmt.Errorf("agent %q: files: %w", name, err)
	}
	env[harness.FilesEnv] = string(files)
	if len(agent.Ports) > 0 {
		// only an agent with ports is told: the others learn nothing about them
		ports := harness.Ports{Ports: map[string]string{}, Hub: project.Hub != nil, Local: project.LocalPorts != nil}
		for portName, port := range agent.Ports {
			ports.Ports[portName] = port.String()
		}
		encoded, err := json.Marshal(ports)
		if err != nil {
			return spec, err
		}
		env[harness.PortsEnv] = string(encoded)
	}
	if hasHome(agent) {
		spec.Mounts = append(spec.Mounts, MountSpec{Source: homeVolume(project.Name, name), Target: homeDir})
		if in.User != "" {
			spec.OwnedVolumes = append(spec.OwnedVolumes, homeVolume(project.Name, name))
		}
		// An engine gives a user with no passwd entry the home "/", which nobody can write. A custom image keeps its own
		// HOME: egzo mounted the volume for the workspaces, not to hand the agent a home.
		if _, set := agent.Env["HOME"]; !set && agent.Harness != "custom" {
			env["HOME"] = homeDir
		}
	}
	spec.Mounts = append(spec.Mounts, MountSpec{Source: project.Name + "_ca", Target: caAgentDir, ReadOnly: true})

	var workspaceNames []string
	for _, mount := range agent.Workspaces {
		declared, ok := project.Workspaces[mount.Name]
		if !ok {
			return spec, fmt.Errorf("agent %q: workspace %q is not declared", name, mount.Name)
		}
		switch {
		case declared.Git.Clone():
			// The clone is a directory inside the instance's home: no volume, no mount. `egzo agent run` makes it.
		case declared.Git != nil:
			spec.Mounts = append(spec.Mounts, worktreeMounts(project.Name, mount.Name, name)...)
			spec.OwnedVolumes = append(spec.OwnedVolumes, WorktreeVolume(project.Name, mount.Name, name))
		case declared.HostDirectory() != "":
			// A directory of the host: never owned or changed. The engine makes it again if it was deleted since `up`.
			spec.Mounts = append(spec.Mounts, MountSpec{Bind: true, Create: true, Source: declared.HostDirectory(), Target: mount.Mount, ReadOnly: mount.Mode == "ro"})
		case declared.Volume != "":
			// An existing engine volume: egzo never owns, labels or changes it, and the engine copies nothing into it.
			spec.Mounts = append(spec.Mounts, MountSpec{Source: declared.Volume, Target: mount.Mount, ReadOnly: mount.Mode == "ro", NoCopy: true})
		default:
			volume := WorkspaceVolume(project.Name, mount.Name)
			spec.Mounts = append(spec.Mounts, MountSpec{Source: volume, Target: mount.Mount, ReadOnly: mount.Mode == "ro"})
			spec.OwnedVolumes = append(spec.OwnedVolumes, volume)
		}
		workspaceNames = append(workspaceNames, strings.TrimPrefix(mount.Mount, config.WorkspaceRoot+"/"))
	}
	// The instance's working directory, as the agent sees it, and where the container starts. A clone's directory is made by
	// `egzo agent run`, after the container started, so the container starts at the workspace root (which exists) and the
	// harness is put in its working directory there (EGZO_WORKDIR).
	spec.WorkingDir = instanceWorkdir(project, agent, name)
	if hasHome(agent) {
		env["EGZO_WORKDIR"] = spec.WorkingDir
	}
	if workdirInClone(project, agent, spec.WorkingDir) {
		spec.WorkingDir = config.WorkspaceRoot
	}
	for _, key := range sortedKeys(env) {
		spec.Env = append(spec.Env, key+"="+env[key])
	}

	if err := spec.applyResources(fmt.Sprintf("agent %q", name), agent.Resources); err != nil {
		return spec, err
	}

	if len(workspaceNames) > 0 {
		var paths []string
		for _, mount := range agent.Workspaces {
			paths = append(paths, mount.Mount)
		}
		env2 := "EGZO_WORKSPACES=" + strings.Join(paths, ":")
		described, err := json.Marshal(describeWorkspaces(project, agent, name))
		if err != nil {
			return spec, err
		}
		spec.Env = append(spec.Env, env2, harness.WorkspacesEnv+"="+string(described))
		sort.Strings(spec.Env)
	}

	spec.Identity.Extra = map[string]string{
		engine.LabelAgentHarness:    agent.Harness,
		engine.LabelAgentWorkspaces: strings.Join(workspaceNames, ","),
	}
	return spec, nil
}

func agentImage(agent config.ResolvedAgent, prefix string) string {
	if agent.Image != "" {
		return agent.Image
	}
	return harnessImage(agent.Harness, prefix)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// containerHash fingerprints a container definition, with the password of an upstream proxy redacted so it never
// enters a label or a snapshot's config hashes.
func containerHash(spec ContainerSpec) string {
	for _, env := range spec.Env {
		if strings.HasPrefix(env, "EGZO_UPSTREAM_PROXY=") {
			redacted := append([]string(nil), spec.Env...)
			for i, item := range redacted {
				if strings.HasPrefix(item, "EGZO_UPSTREAM_PROXY=") {
					redacted[i] = "EGZO_UPSTREAM_PROXY=" + redactProxyURL(strings.TrimPrefix(item, "EGZO_UPSTREAM_PROXY="))
				}
			}
			spec.Env = redacted
			break
		}
	}
	return hash(spec)
}

// redactProxyURL keeps the scheme, host, port and path of an upstream proxy URL, never its credentials.
func redactProxyURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "redacted"
	}
	parsed.User = nil
	return parsed.String()
}

// hash fingerprints a resource definition. Identity is excluded from the hashed JSON, so the
// project directory, which does not change what runs, never forces a recreate; the semantic
// labels are hashed through the spec fields they derive from.
func hash(spec any) string {
	data, err := json.Marshal(struct {
		Revision int
		Spec     any
	}{revision, spec})
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// starterEnv tells the agent who started it, and whether it is unattended: its instructions say so (harness.Starter).
func starterEnv(from InstanceIdentity) []string {
	actor := from.Actor
	if actor == "" {
		actor = names.Operator
	}
	env := []string{harness.StarterEnv + "=" + actor}
	if from.StarterName != "" {
		env = append(env, harness.StarterNameEnv+"="+from.StarterName)
	}
	if from.Unattended {
		env = append(env, harness.UnattendedEnv+"=1")
	}
	return env
}
