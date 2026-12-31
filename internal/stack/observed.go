// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/go-connections/nat"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/gitident"
	"github.com/egzo-ai/egzo/internal/names"
)

// Resource is one existing engine resource that belongs to a project.
type Resource struct {
	Type     string // container, network or volume
	ID       string
	Name     string
	State    string   // containers only
	Health   string   // containers only
	Networks []string // containers only: names of the networks it is attached to
	Volumes  []string // containers only: names of the volumes it mounts
	Runtime  string   // containers only: the OCI runtime it was made for, when the engine says
	// HostPorts are the ports a container publishes on the host, as it was created with them: they stay taken while it is stopped.
	HostPorts []int
	// Bindings are the ports a container was made to publish (HostConfig.PortBindings), and Published those the engine publishes for it
	// now (NetworkSettings.Ports). Published can lack some of Bindings: a container that started without the network its ports are
	// published on publishes none (#551).
	Bindings   []PortBinding
	Published  []PortBinding
	Service    string
	Kind       string
	ConfigHash string
	ProjectDir string
	// Workspace is the workspace a volume belongs to.
	Workspace string
	// Instance, Actor and TemplateHash come from the labels of what belongs to an instance.
	Instance     string
	Actor        string
	TemplateHash string
	InstanceID   string    // on the container and the network of an instance
	Created      time.Time // containers only
	// AHP says an instance's container was spawned in AHP mode.
	AHP bool
	// Principal is who an instance's container works for in the end (engine.LabelPrincipal), when it says so in a form egzo writes.
	Principal string
	// GitIdentity is the commit identity fixed at spawn, for the agent or only for those it spawns, from the agent's labels.
	GitIdentity *gitident.Identity
	// Image is what the container was made from, as it was named, and ImageID the image itself: a tag can name another image since.
	Image, ImageID string
}

// Observed is everything that exists on the engine for a project.
type Observed struct {
	Resources []Resource
	// Replaced are the containers a recreate set aside and did not get to remove, whose successor is there. They only wait to be removed:
	// nothing else may take one for its instance, which would start two agents on one home.
	Replaced []Resource
	// Ignored is what carries the project's label but labels egzo never writes (engine.IdentityOf): it is not the project's, and
	// nothing is done to it. Each says what and why.
	Ignored []string
}

func (o Observed) find(kind, name string) *Resource {
	for i := range o.Resources {
		if o.Resources[i].Type == kind && o.Resources[i].Name == name {
			return &o.Resources[i]
		}
	}
	return nil
}

func projectFilter(project string) filters.Args {
	return filters.NewArgs(filters.Arg("label", engine.LabelProject+"="+project))
}

// resourceFrom reads a resource from its labels; an error when they are not labels egzo writes.
func resourceFrom(kind, id, name string, labels map[string]string) (Resource, error) {
	identity, err := engine.IdentityOf(labels)
	if err != nil {
		return Resource{}, fmt.Errorf("%s %s: %w", kind, name, err)
	}
	return Resource{
		Type:       kind,
		ID:         id,
		Name:       name,
		Service:    identity.Service,
		Kind:       identity.Kind,
		ConfigHash: identity.ConfigHash,
		ProjectDir: identity.ProjectDir,

		Workspace:    identity.Workspace,
		Instance:     identity.Instance,
		Actor:        identity.Actor,
		TemplateHash: identity.TemplateHash,
		InstanceID:   identity.InstanceID,
		AHP:          labels[engine.LabelAgentAHP] == "1",
		Principal:    principalLabel(labels),
		GitIdentity:  engine.GitIdentityOf(labels),
	}, nil
}

// principalLabel is the principal label, empty when it is not operator or user:<id>.
func principalLabel(labels map[string]string) string {
	if p := labels[engine.LabelPrincipal]; names.Actor(p, "user") {
		return p
	}
	return ""
}

// take adds a resource read from its labels, or what is wrong with them to Ignored.
func (o *Observed) take(r Resource, err error) {
	if err != nil {
		o.Ignored = append(o.Ignored, err.Error())
		return
	}
	o.Resources = append(o.Resources, r)
}

// Observe lists every container, network and volume labelled as belonging to project.
func Observe(ctx context.Context, c *engine.Client, project string) (Observed, error) {
	f := projectFilter(project)
	observed, err := observeContainers(ctx, c, f)
	if err != nil {
		return observed, err
	}

	networks, err := c.API.NetworkList(ctx, network.ListOptions{Filters: f})
	if err != nil {
		return observed, fmt.Errorf("list networks: %w", err)
	}
	for _, item := range networks {
		observed.take(resourceFrom("network", item.ID, item.Name, item.Labels))
	}

	volumes, err := c.API.VolumeList(ctx, volume.ListOptions{Filters: f})
	if err != nil {
		return observed, fmt.Errorf("list volumes: %w", err)
	}
	for _, item := range volumes.Volumes {
		observed.take(resourceFrom("volume", item.Name, item.Name, item.Labels))
	}

	sort.Slice(observed.Resources, func(i, j int) bool {
		a, b := observed.Resources[i], observed.Resources[j]
		return a.Type+a.Name < b.Type+b.Name
	})
	return observed, nil
}

// ObserveRelays lists only the project's relays: what a reader of their published ports needs, at the cost of one listing and an
// inspect per relay.
func ObserveRelays(ctx context.Context, c *engine.Client, project string) (Observed, error) {
	f := projectFilter(project)
	f.Add("label", engine.LabelKind+"="+kindRelay)
	return observeContainers(ctx, c, f)
}

// observeContainers lists and inspects the containers the filters name.
func observeContainers(ctx context.Context, c *engine.Client, f filters.Args) (Observed, error) {
	var observed Observed
	containers, err := c.API.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		return observed, fmt.Errorf("list containers: %w", err)
	}
	// The lease that is the project's lock is the engine's business, not the project's: it never shows.
	containers = slices.DeleteFunc(containers, func(item container.Summary) bool { return item.Labels[engine.LabelKind] == kindLock })
	// One inspect per container, a few at a time: each is a round trip to the engine.
	found := make([]Resource, len(containers))
	ignored := make([]error, len(containers))
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, item := range containers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			name := ""
			if len(item.Names) > 0 {
				name = strings.TrimPrefix(item.Names[0], "/")
			}
			resource, err := resourceFrom("container", item.ID, name, item.Labels)
			if err != nil {
				ignored[i] = err
				return
			}
			resource.State = item.State
			resource.Created = time.Unix(item.Created, 0)
			resource.Image, resource.ImageID = item.Image, item.ImageID
			if inspected, err := c.API.ContainerInspect(ctx, item.ID); err == nil {
				inspectedInto(&resource, inspected)
			}
			found[i] = resource
		}()
	}
	wg.Wait()
	for i := range found {
		observed.take(found[i], ignored[i])
	}
	observed.splitReplaced()
	return observed, nil
}

// inspectedInto adds what an inspect says of a container. Its state is the inspect's: read in the same answer as the ports, it cannot
// say running of a container whose ports were read stopped.
func inspectedInto(resource *Resource, inspected container.InspectResponse) {
	resource.ImageID = inspected.Image
	if inspected.Config != nil {
		resource.Image = inspected.Config.Image
	}
	if inspected.State != nil {
		if inspected.State.Status != "" {
			resource.State = string(inspected.State.Status)
		}
		if inspected.State.Health != nil {
			resource.Health = inspected.State.Health.Status
		}
	}
	if inspected.HostConfig != nil {
		resource.Runtime = inspected.HostConfig.Runtime
		resource.Bindings = bindingsOf(inspected.HostConfig.PortBindings)
		for _, b := range resource.Bindings {
			resource.HostPorts = append(resource.HostPorts, b.HostPort)
		}
	}
	for _, mounted := range inspected.Mounts {
		if mounted.Type == mount.TypeVolume {
			resource.Volumes = append(resource.Volumes, mounted.Name)
		}
	}
	if inspected.NetworkSettings != nil {
		resource.Published = bindingsOf(inspected.NetworkSettings.Ports)
		for networkName := range inspected.NetworkSettings.Networks {
			resource.Networks = append(resource.Networks, networkName)
		}
		sort.Strings(resource.Networks)
	}
}

// bindingsOf reads a port map, sorted.
func bindingsOf(ports nat.PortMap) []PortBinding {
	var out []PortBinding
	for port, bindings := range ports {
		for _, binding := range bindings {
			if hostPort, err := strconv.Atoi(binding.HostPort); err == nil {
				out = append(out, PortBinding{Port: port.Int(), Protocol: port.Proto(), HostIP: binding.HostIP, HostPort: hostPort})
			}
		}
	}
	slices.SortFunc(out, func(a, b PortBinding) int {
		return cmp.Or(cmp.Compare(a.Port, b.Port), cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.HostPort, b.HostPort), cmp.Compare(a.HostIP, b.HostIP))
	})
	return out
}

// CheckOwnership refuses to work when the project name is already used by a project that was
// created from another directory. There is no override: rename one of the projects.
func CheckOwnership(observed Observed, project, dir string) error {
	for _, r := range observed.Resources {
		if r.ProjectDir != "" && r.ProjectDir != dir {
			hint := "run `egzo project down --volumes` from that directory, which deletes its workspaces and its agents' data too"
			return fmt.Errorf("project %q already exists from another directory (%s); "+
				"rename this project (-p, EGZO_PROJECT_NAME or name:) or %s",
				project, r.ProjectDir, hint)
		}
	}
	return nil
}
