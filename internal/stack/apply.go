// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/docker/go-connections/nat"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/strslice"

	egzoconfig "github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

const (
	stopTimeoutSeconds = 5
	healthyTimeout     = 90 * time.Second
)

// Apply executes a plan. With dryRun it only reports what it would do.
func Apply(ctx context.Context, c *engine.Client, desired Desired, plan []Action, dryRun bool, out io.Writer) error {
	if len(plan) == 0 {
		return nil
	}
	if dryRun {
		for _, action := range plan {
			fmt.Fprintf(out, "would %s\n", action)
		}
		return nil
	}

	creating := map[string]bool{}
	for _, action := range plan {
		if action.Type == "container" && action.Verb == "create" {
			creating[action.Name] = true
		}
	}
	pulled := map[string]bool{}
	for _, spec := range desired.Containers {
		if creating[spec.Name] && !pulled[spec.Image] {
			pulled[spec.Image] = true
			if err := ensureImage(ctx, c, spec.Image); err != nil {
				return err
			}
		}
	}

	out = &lockedWriter{w: out}
	return runConcurrently(ctx, plan, dependencies(desired, plan), func(ctx context.Context, action Action) error {
		fmt.Fprintln(out, action)
		if err := run(ctx, c, desired, action); err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		return nil
	})
}

func run(ctx context.Context, c *engine.Client, desired Desired, action Action) error {
	switch action.Verb + " " + action.Type {
	case "remove container":
		return removeContainer(ctx, c, action.ID)
	case "remove network":
		return c.API.NetworkRemove(ctx, action.ID)
	case "remove volume":
		return c.API.VolumeRemove(ctx, action.ID, true)
	case "create network":
		for _, spec := range desired.Networks {
			if spec.Name == action.Name {
				_, err := c.API.NetworkCreate(ctx, spec.Name, engine.NetworkOptions(spec.Internal, spec.Identity.Labels()))
				return err
			}
		}
	case "create volume":
		for _, spec := range desired.Volumes {
			if spec.Name == action.Name {
				// ensureVolume inspects first: Docker's VolumeCreate silently returns an existing volume of that
				// name, which would adopt a user's volume, chown it and let an undo delete it.
				_, err := ensureVolume(ctx, c, spec.Name, spec.Identity)
				return err
			}
		}
	case "create container":
		for _, spec := range desired.Containers {
			if spec.Name == action.Name {
				_, err := createContainer(ctx, c, spec, desired.PrepImage)
				return err
			}
		}
	case "connect network":
		return connectSidecar(ctx, c, action.Name, action.Peer, action.Alias)
	case "disconnect network":
		return c.API.NetworkDisconnect(ctx, action.ID, action.Peer, true)
	case "start container":
		if err := c.API.ContainerStart(ctx, action.ID, container.StartOptions{}); err != nil {
			return err
		}
		return WaitHealthy(ctx, c, action.ID)
	}
	return fmt.Errorf("no such action")
}

// forceRemove removes a container, running or not, with the anonymous volumes the engine made for the VOLUMEs of its image: nothing else
// uses them, and no label says whose they are. Volumes with a name stay.
var forceRemove = container.RemoveOptions{Force: true, RemoveVolumes: true}

func removeContainer(ctx context.Context, c *engine.Client, id string) error {
	timeout := stopTimeoutSeconds
	_ = c.API.ContainerStop(ctx, id, container.StopOptions{Timeout: &timeout})
	err := c.API.ContainerRemove(ctx, id, forceRemove)
	if cerrdefs.IsNotFound(err) {
		return nil // already gone: a file helper may have removed itself after the listing
	}
	return err
}

// confine sets what a container may do: every capability dropped and no-new-privileges, unless an agent's template says otherwise with
// drop_capabilities: false (the engine's own capabilities, and setuid programs may raise privileges), cap_add and security_opt.
func confine(host *container.HostConfig, spec ContainerSpec) {
	host.CapDrop, host.SecurityOpt = strslice.StrSlice{"ALL"}, []string{"no-new-privileges"}
	if spec.KeepCapabilities {
		host.CapDrop, host.SecurityOpt = nil, nil
	}
	host.CapAdd = strslice.StrSlice(spec.CapAdd)
	for _, option := range spec.SecurityOpt {
		if option == "systempaths=unconfined" { // a CLI option: the API takes the paths
			host.MaskedPaths, host.ReadonlyPaths = []string{}, []string{}
			continue
		}
		host.SecurityOpt = append(host.SecurityOpt, option)
	}
}

// createContainer creates, starts and waits for a container. It returns the container's id as soon as
// there is one, even with an error, so that a caller that created it can remove it again.
func createContainer(ctx context.Context, c *engine.Client, spec ContainerSpec, prepImage string) (string, error) {
	id, err := createContainerSpec(ctx, c, spec, prepImage)
	if err != nil {
		return id, err
	}
	if err := c.API.ContainerStart(ctx, id, container.StartOptions{}); err != nil {
		return id, err
	}
	if err := WaitHealthy(ctx, c, id); err != nil {
		return id, err
	}
	if spec.Identity.Kind == kindAgent {
		return id, settle(ctx, c, id)
	}
	return id, nil
}

// createContainerSpec creates a container and gives it what it needs before it starts: the passwd entry of the user it runs as,
// its volumes, and the hosts of the sidecars on its network. It does not start it, so a job can put its bundle and egzo's helper
// in it first (#366).
func createContainerSpec(ctx context.Context, c *engine.Client, spec ContainerSpec, prepImage string) (string, error) {
	config := &container.Config{
		Image:      spec.Image,
		Cmd:        strslice.StrSlice(spec.Cmd),
		User:       spec.User,
		Env:        spec.Env,
		Labels:     spec.Identity.Labels(),
		WorkingDir: spec.WorkingDir,
	}
	if spec.SetEntrypoint {
		config.Entrypoint = strslice.StrSlice(spec.Entrypoint)
	}
	if len(spec.Healthcheck) > 0 {
		config.Healthcheck = healthConfig(spec.Healthcheck, c.APIAtLeast("1.44"))
	}
	host := &container.HostConfig{
		NetworkMode:    container.NetworkMode(spec.Network),
		ReadonlyRootfs: spec.ReadonlyRootfs,
		Sysctls:        spec.Sysctls,
		Init:           &spec.Init,
		Runtime:        spec.Runtime,
		Resources:      container.Resources{NanoCPUs: spec.NanoCPUs, Memory: spec.Memory, MemorySwap: spec.MemorySwap},
		ExtraHosts:     spec.ExtraHosts,
	}
	confine(host, spec)
	if spec.PidsLimit > 0 {
		limit := spec.PidsLimit
		host.Resources.PidsLimit = &limit
	}
	// No LogConfig: the engine's default logging is the sysadmin's choice (docs/troubleshooting.md, "Container logs").
	host.Tmpfs = spec.Tmpfs
	host.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyMode(spec.Restart)}
	for _, m := range spec.Mounts {
		if m.NoCopy {
			// An existing engine volume is mounted through HostConfig.Binds with "nocopy": Podman's
			// Docker-compatible API ignores Mount.VolumeOptions.NoCopy, while both engines honor this.
			if m.Bind || !egzoconfig.ValidVolumeName(m.Source) || strings.ContainsAny(m.Target, ":,\r\n") {
				return "", fmt.Errorf("cannot build the no-copy bind mount of %q at %q", m.Source, m.Target)
			}
			mode := "rw,nocopy"
			if m.ReadOnly {
				mode = "ro,nocopy"
			}
			host.Binds = append(host.Binds, m.Source+":"+m.Target+":"+mode)
			continue
		}
		if m.Bind && m.Create {
			// Through HostConfig.Binds, as Docker Compose does: every engine and API version creates a missing directory there.
			if strings.ContainsAny(m.Source+m.Target, ":\r\n") {
				return "", fmt.Errorf("cannot mount %q at %q: the engine takes no ':' in either", m.Source, m.Target)
			}
			mode := "rw"
			if m.ReadOnly {
				mode = "ro"
			}
			host.Binds = append(host.Binds, m.Source+":"+m.Target+":"+mode)
			continue
		}
		kind := mount.TypeVolume
		if m.Bind {
			kind = mount.TypeBind
		}
		host.Mounts = append(host.Mounts, mount.Mount{Type: kind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	if len(spec.Publish) > 0 {
		config.ExposedPorts = nat.PortSet{}
		host.PortBindings = nat.PortMap{}
		for _, p := range spec.Publish {
			port := nat.Port(fmt.Sprintf("%d/%s", p.Port, p.Protocol))
			config.ExposedPorts[port] = struct{}{}
			host.PortBindings[port] = append(host.PortBindings[port], nat.PortBinding{HostIP: p.HostIP, HostPort: fmt.Sprint(p.HostPort)})
		}
	}
	if spec.Identity.Kind == kindAgent || spec.Identity.Kind == kindJob {
		hosts, err := sidecarHosts(ctx, c, spec.Network)
		if err != nil {
			return "", err
		}
		host.ExtraHosts = append(host.ExtraHosts, hosts...)
	}
	networking := &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{spec.Network: {}}}

	created, err := c.API.ContainerCreate(ctx, config, host, networking, nil, spec.Name)
	if err != nil {
		return "", err
	}
	if spec.Identity.Kind == kindAgent || spec.Identity.Kind == kindJob {
		if err := ensureUserEntry(ctx, c, created.ID, spec.Env); err != nil {
			_ = c.API.ContainerRemove(ctx, created.ID, forceRemove) // best effort cleanup
			return "", err
		}
	}
	if err := chownVolumes(ctx, c, prepImage, spec.User, spec.OwnedVolumes, spec.Identity); err != nil {
		_ = c.API.ContainerRemove(ctx, created.ID, forceRemove) // best effort cleanup
		return "", err
	}
	if spec.ExtraNetwork != "" {
		if err := c.API.NetworkConnect(ctx, spec.ExtraNetwork, created.ID, &network.EndpointSettings{}); err != nil {
			_ = c.API.ContainerRemove(ctx, created.ID, forceRemove) // best effort cleanup
			return "", err
		}
	}
	return created.ID, nil
}

// settleTime is how long an agent must stay up before `up` calls it converged: a harness that
// cannot start (a bad image, a crash on its first read of the configuration) dies within moments,
// and `up` should say so instead of reporting a project whose agent is already gone.
const settleTime = 600 * time.Millisecond

func settle(ctx context.Context, c *engine.Client, id string) error {
	deadline := time.Now().Add(settleTime)
	for time.Now().Before(deadline) {
		inspected, err := c.API.ContainerInspect(ctx, id)
		if err != nil {
			return err
		}
		if !inspected.State.Running && !inspected.State.Restarting {
			return fmt.Errorf("container exited with code %d\n%s", inspected.State.ExitCode, tail(ctx, c, id))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

// healthConfig probes fast until the first success so startup is not paced by the interval, then
// slowly: every probe result is written to the engine's disk. An engine whose API predates the start interval
// (1.44, which Podman's Docker-compatible API did at the time of writing) keeps a short fixed interval.
func healthConfig(command []string, startInterval bool) *container.HealthConfig {
	health := &container.HealthConfig{
		Test:    append([]string{"CMD"}, command...),
		Timeout: 3 * time.Second,
	}
	if !startInterval {
		health.Interval = time.Second
		health.Retries = 60
		return health
	}
	health.StartPeriod = healthyTimeout
	health.StartInterval = 100 * time.Millisecond
	health.Interval = 10 * time.Second
	health.Retries = 3
	return health
}

// WaitHealthy blocks until the container is healthy: converged means ready, not just started. A restart returns when the
// container started, not when it answers, so a caller that hands it work at once waits here first.
func WaitHealthy(ctx context.Context, c *engine.Client, id string) error {
	deadline := time.Now().Add(healthyTimeout)
	for time.Now().Before(deadline) {
		inspected, err := c.API.ContainerInspect(ctx, id)
		if err != nil {
			return err
		}
		switch {
		case !inspected.State.Running && !inspected.State.Restarting:
			return fmt.Errorf("container exited with code %d\n%s", inspected.State.ExitCode, tail(ctx, c, id))
		case inspected.State.Health == nil && inspected.State.Running:
			return nil
		case inspected.State.Health != nil && inspected.State.Health.Status == "healthy":
			return nil
		case inspected.State.Health != nil && inspected.State.Health.Status == "unhealthy":
			return fmt.Errorf("container is unhealthy\n%s", tail(ctx, c, id))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("container not healthy after %s\n%s", healthyTimeout, tail(ctx, c, id))
}

func tail(ctx context.Context, c *engine.Client, id string) string {
	logs, err := c.API.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true, Tail: "20"})
	if err != nil {
		return ""
	}
	defer func() { _ = logs.Close() }() // read only
	data, _ := io.ReadAll(logs)
	return strings.TrimSpace(string(data))
}

// ResolveImages says which image each container's image name stands for on the engine now, for those it has. A name it does not have
// is pulled when the container is made, and the plan makes no other decision on it.
func ResolveImages(ctx context.Context, c *engine.Client, desired *Desired) {
	desired.ImageIDs = map[string]string{}
	for _, spec := range desired.Containers {
		if _, done := desired.ImageIDs[spec.Image]; done || spec.Image == "" {
			continue
		}
		if inspected, err := c.API.ImageInspect(ctx, spec.Image); err == nil {
			desired.ImageIDs[spec.Image] = inspected.ID
		} else {
			desired.ImageIDs[spec.Image] = ""
		}
	}
}

// EnsureImage pulls image when it is not already present, with the credentials of the Docker configuration for its registry
// when it has any. A job runs the digest its approval covers, so the link makes sure that exact image is on the engine first.
func EnsureImage(ctx context.Context, c *engine.Client, ref string) error {
	return ensureImage(ctx, c, ref)
}

// ensureImage pulls image when it is not already present, with the credentials of the Docker
// configuration for its registry when it has any.
func ensureImage(ctx context.Context, c *engine.Client, ref string) error {
	return ensureImageReporting(ctx, c, ref, nil)
}

// ensureImageReporting is ensureImage, calling pulling before it asks the engine to pull the image: only when a pull is needed.
func ensureImageReporting(ctx context.Context, c *engine.Client, ref string, pulling func()) error {
	if _, err := c.API.ImageInspect(ctx, ref); err == nil {
		return nil
	} else if !cerrdefs.IsNotFound(err) {
		return err
	}
	if strings.HasPrefix(ref, BuildRepository) {
		return fmt.Errorf("image %s was built by `egzo project up` and is no longer on the engine (removed or pruned): run `egzo project up` again", ref)
	}
	if pulling != nil {
		pulling()
	}
	options := image.PullOptions{}
	if data, err := os.ReadFile(filepath.Join(dockerConfigDir(), "config.json")); err == nil {
		options.RegistryAuth = registryAuth(ref, data)
	}
	reader, err := c.API.ImagePull(ctx, ref, options)
	if err == nil {
		defer func() { _ = reader.Close() }() // read only
		err = checkPullStream(reader)
	}
	if err != nil {
		return fmt.Errorf("image %s is not available locally and could not be pulled: %w\n"+
			"(sidecar images come from EGZO_IMAGE; a harness image comes from EGZO_HARNESS_PREFIX, which replaces "+
			"%q, or from the agent's image: key; a private registry needs `docker login`)", ref, err, DefaultHarnessPrefix)
	}
	return nil
}

// checkPullStream reads the progress of a pull to its end. The engine answers 200 and reports a failed
// layer or a missing manifest inside the stream, so success is the absence of an error message there.
func checkPullStream(reader io.Reader) error {
	decoder := json.NewDecoder(reader)
	for {
		var message struct {
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := decoder.Decode(&message); err != nil {
			if err == io.EOF {
				return nil
			}
			return fmt.Errorf("unreadable pull progress: %w", err)
		}
		if message.Error != "" || message.ErrorDetail.Message != "" {
			return errors.New(strings.TrimSpace(message.Error + " " + message.ErrorDetail.Message))
		}
	}
}

func dockerConfigDir() string {
	if dir := os.Getenv("DOCKER_CONFIG"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".docker")
}

// registryAuth is the X-Registry-Auth value for the registry of ref, from a Docker config.json, or ""
// when that file has no credentials for it (credential helpers are not supported).
func registryAuth(ref string, configJSON []byte) string {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return ""
	}
	var config struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	if json.Unmarshal(configJSON, &config) != nil {
		return ""
	}
	domain := reference.Domain(named)
	for key, entry := range config.Auths {
		host := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(key, "https://"), "http://"), "/")
		host, _, _ = strings.Cut(host, "/")
		if host != domain && !(domain == "docker.io" && (host == "index.docker.io" || host == "registry-1.docker.io")) {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(entry.Auth)
		user, password, ok := strings.Cut(string(raw), ":")
		if err != nil || !ok {
			continue
		}
		encoded, _ := json.Marshal(map[string]string{"username": user, "password": password})
		return base64.URLEncoding.EncodeToString(encoded)
	}
	return ""
}

// DownOptions say what `down` removes besides the containers, the networks and egzo's own state (control, the CA, the sign-ins, the link's key).
type DownOptions struct {
	// Volumes removes the data too: what the agents have (RemovedAgent) and the workspaces, base clones and directories.
	Volumes bool
}

// Down removes a project: its containers, then their networks, then the volumes of egzo's own state, and the data in the others only when
// asked. Existing engine volumes and directories of the host are never touched. env.Image must be of this release.
func Down(ctx context.Context, c *engine.Client, observed Observed, env PrepEnv, project, dir string, options DownOptions, out io.Writer) error {
	out = &lockedWriter{w: out}
	// The control volume outlives the project never: the agents registered in it must
	// not, or the next `up` would accept messages for instances that do not exist.
	for _, r := range observed.Resources {
		if r.Type == "container" && r.Kind == kindControl && r.State == "running" {
			project := strings.TrimSuffix(r.Name, "-control-1")
			for _, instance := range observed.Instances() {
				_ = unregisterControl(ctx, c, project, instance.ID) // best effort: an agent that is gone
			}
		}
	}
	unlink(ctx, c, observed, out)
	// Containers first, then the networks they were on, then the volumes. Within a kind nothing
	// depends on anything, and stopping containers is where the time goes, so do it together.
	for _, kind := range []string{"container", "network", "volume"} {
		var keys map[string]string // of the disks that go, read while their volumes exist
		if kind == "volume" && options.Volumes {
			keys = allDiskKeys(ctx, c, observed, env, project, dir, out)
		}
		var actions []Action
		kept := false
		for _, r := range slices.Concat(observed.Resources, observed.Replaced) {
			if r.Type != kind || (r.Type == "volume" && r.Kind == kindDisks) {
				continue
			}
			if what := dataVolume(r); what != "" && !options.Volumes {
				fmt.Fprintf(out, "keep volume %s (%s)\n", r.Name, what)
				kept = true
				continue
			}
			actions = append(actions, Action{Verb: "remove", Type: kind, Name: r.Name, ID: r.ID})
		}
		if kept {
			fmt.Fprintln(out, "`egzo project down --volumes` deletes what is kept, and `egzo agent rm NAME` what one agent has")
		}
		deps := make([][]int, len(actions))
		err := runConcurrently(ctx, actions, deps, func(ctx context.Context, a Action) error {
			fmt.Fprintf(out, "remove %s %s\n", a.Type, a.Name)
			if err := run(ctx, c, Desired{}, a); err != nil {
				return fmt.Errorf("remove %s %s: %w", a.Type, a.Name, err)
			}
			return nil
		})
		if kind == "volume" {
			if disksErr := downDisks(context.WithoutCancel(ctx), c, observed, env, project, dir, keys, options.Volumes && err == nil, out); err == nil {
				err = disksErr
			}
		}
		if err != nil {
			return err
		}
	}
	_, err := removeBuilds(ctx, c, project, nil, out)
	return err
}

// downDisks deletes the disk images in keys, of homes that went, and then the disks volume: whatever it holds with all, or once it is empty.
func downDisks(ctx context.Context, c *engine.Client, observed Observed, env PrepEnv, project, dir string, keys map[string]string, all bool, out io.Writer) error {
	disks := observed.find("volume", DisksVolume(project))
	if disks == nil || !all {
		return warnImagesLeft(forgetDisks(ctx, c, env, observed, project, dir, keys, true, out), out)
	}
	if err := warnImagesLeft(forgetDisks(ctx, c, env, observed, project, dir, keys, false, out), out); err != nil {
		return err
	}
	fmt.Fprintf(out, "remove volume %s\n", disks.Name)
	return c.API.VolumeRemove(ctx, disks.Name, true)
}

// allDiskKeys are the registration keys of every home of the project, those of which only the disk image is left included.
func allDiskKeys(ctx context.Context, c *engine.Client, observed Observed, env PrepEnv, project, dir string, out io.Writer) map[string]string {
	if observed.find("volume", DisksVolume(project)) == nil {
		return nil
	}
	var homes []string
	for _, r := range observed.Resources {
		if r.Type == "volume" && r.Kind == kindAgent {
			homes = append(homes, r.Name)
		}
	}
	keys := diskKeys(ctx, c, observed, project, homes)
	contents, err := readVolumeContents(ctx, c, env, observed, project, dir)
	if err != nil { // the images go with their volume: what is left is their registrations, a few files until the host restarts
		fmt.Fprintf(out, "warning: %v\n", err)
	}
	for file := range contents.Images {
		if name, ok := diskImageInstance(project, file); ok {
			if home := homeVolume(project, name); keys[home] == "" {
				keys[home] = "" // the disk helper tells its key
			}
		}
	}
	return keys
}

// dataVolume says what a volume holds that is people's and agents' work, and is empty for egzo's own state. `down` keeps it unless told.
func dataVolume(r Resource) string {
	switch {
	case r.Type != "volume":
		return ""
	case r.Kind == kindAgent:
		return "home of " + r.Instance
	case r.Kind != kindWorkspace:
		return ""
	case r.Instance != "":
		return fmt.Sprintf("worktree of %s in workspace %s", r.Instance, r.Workspace)
	case strings.HasSuffix(r.Name, ".base"):
		return "base clone of workspace " + r.Workspace
	}
	return "workspace " + r.Workspace
}

// Report is what an agent last said about itself and what it is doing, as the control sidecar knows it.
type Report struct {
	Status   string
	Activity string
	Open     int  // requests the agent has fetched and not resolved
	Waiting  bool // it has asked a question nobody has answered
	Exposed  []Exposure
	// ImageRelease is the egzo release that built the agent's image, when its image says (ImageReleases).
	ImageRelease string
}

// Exposure is a port an agent has open, as the control sidecar says it: Where is hub or local, and Address is where people reach it.
type Exposure struct {
	Name     string `json:"name"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	Where    string `json:"where"`
	ID       string `json:"id,omitempty"`
	Address  string `json:"address"`
}

// LocalPortsNotPublished is what ps says of a running instance whose relay does not publish all its local ports.
const LocalPortsNotPublished = "(local ports not published: egzo project up repairs them)"

// Row is one container of a project as `egzo ps` shows it.
type Row struct {
	Name     string     `json:"name"`
	ID       string     `json:"id,omitempty"` // an instance's id; a sidecar has none
	Service  string     `json:"service"`
	Kind     string     `json:"kind"`
	State    string     `json:"state"`
	Health   string     `json:"health"`
	Activity string     `json:"activity"`
	Open     int        `json:"open"`
	Waiting  bool       `json:"waiting"`
	Status   string     `json:"status"`
	Actor    string     `json:"actor"`
	Created  time.Time  `json:"created"`
	Stale    bool       `json:"stale"`
	Exposed  []Exposure `json:"exposed,omitempty"`
	// ImageRelease is the egzo release that built an agent's image, when the image says.
	ImageRelease string `json:"imageRelease,omitempty"`
}

// Rows describes a project's containers. reported holds what the control sidecar knows of each agent,
// by instance name; published, when the templates could be read, says which instances are stale.
func Rows(observed Observed, reported map[string]Report, published *Published) []Row {
	var rows []Row
	for _, r := range observed.Resources {
		if r.Type != "container" {
			continue
		}
		row := Row{Name: r.Name, Service: r.Service, Kind: r.Kind, State: r.State, Health: r.Health, Actor: r.Actor, Created: r.Created}
		if r.Kind == kindLink {
			row.Status = termsafe.Truncate(termsafe.Line(reported[LinkReport].Status), 200)
		}
		if r.Kind == kindControl {
			row.Status = termsafe.Truncate(termsafe.Line(reported[ControlReport].Status), 200)
		}
		if r.Kind == kindAgent {
			row.Name = r.Instance // what every command takes
			row.ID = r.InstanceID
			report := reported[r.Instance]
			row.Open, row.Waiting, row.Status = report.Open, report.Waiting, termsafe.Truncate(termsafe.Line(report.Status), 200)
			row.Activity, row.Exposed, row.ImageRelease = report.Activity, report.Exposed, report.ImageRelease
			switch {
			case r.State != "running":
				row.Activity, row.Exposed = "stopped", nil // nothing can reach it, and its next boot ends them
			case row.Activity == "":
				row.Activity = "starting"
			}
			if missing := unpublishedOf(observed, r); len(missing) > 0 {
				// what the agent opened locally on a port its relay does not publish is not reachable (#551)
				down := Unpublished{r.Instance: missing}
				row.Exposed = slices.DeleteFunc(slices.Clone(row.Exposed), func(e Exposure) bool {
					return e.Where == "local" && down.Hides(r.Instance, e.Port, e.Protocol)
				})
				row.Status = strings.TrimSpace(row.Status + " " + LocalPortsNotPublished)
			}
			if published != nil {
				row.Stale = Instance{Template: r.Service, TemplateHash: r.TemplateHash}.Stale(*published)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// WriteStatus prints a project's containers.
func WriteStatus(rows []Row, now time.Time, out io.Writer) {
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tSERVICE\tSTATE\tHEALTH\tACTIVITY\tOPEN\tWAITING\tACTOR\tAGE\tSTALE\tPORTS\tSTATUS")
	for _, row := range rows {
		open, waiting, stale := "", "", ""
		if row.Kind == kindAgent {
			open = fmt.Sprint(row.Open)
			if row.Waiting {
				waiting = "yes"
			}
			if row.Stale {
				stale = "stale"
			}
		}
		ports := make([]string, len(row.Exposed))
		for i, e := range row.Exposed {
			ports[i] = termsafe.Line(e.Name) + ":" + termsafe.Line(e.Where)
		}
		status := row.Status
		if hint := ImageHint(row.ImageRelease); hint != "" {
			status = strings.TrimSpace(status + " (" + hint + ")")
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			row.Name, row.Service, row.State, row.Health, row.Activity, open, waiting, termsafe.Line(row.Actor), Age(now.Sub(row.Created)), stale, strings.Join(ports, ","), status)
	}
	_ = table.Flush() // the output: nowhere else to report it
}

// Age is a duration as ps shows it: the largest unit that fits, 5s, 7m, 3h, 2d.
func Age(d time.Duration) string {
	switch {
	case d < 0:
		return ""
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// unpublishedOf are the ports the relay of a running instance does not publish.
func unpublishedOf(observed Observed, agent Resource) []PortBinding {
	if agent.State != "running" {
		return nil
	}
	if relay := relayOf(observed, agent.Instance); relay != nil {
		return unpublished(*relay)
	}
	return nil
}
