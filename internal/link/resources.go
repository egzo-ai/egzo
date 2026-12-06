// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"context"
	"encoding/json"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/stack"
)

const (
	// resourcesAtOnce is how many agents are read at once: an inspect each, and for a running one a reading of its stats, which takes the
	// engine about a second (it waits for a second reading to say the CPU used between the two).
	resourcesAtOnce = 8
	// statsLimit is how long one agent's stats may take: one that is slow shows no usage, and the others do.
	statsLimit = 5 * time.Second
	// maxStats is the most a reading of stats may be: one is a few KiB.
	maxStats = 1 << 20
)

// Resources says, for each of the project's agents, its runtime, its memory and CPU limits from its container, and for a running one what
// it uses now, from one reading of the engine's stats. An agent removed while it is read is left out.
func (d *Engine) Resources(ctx context.Context, project string) ([]hublink.Resources, error) {
	agents, err := d.client.API.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(
		filters.Arg("label", engine.LabelProject+"="+project), filters.Arg("label", engine.LabelKind+"="+kindAgent))})
	if err != nil {
		return nil, err
	}
	info, err := d.client.API.Info(ctx)
	if err != nil {
		return nil, err
	}
	engineName, templates := "docker", map[string]string(nil)
	if d.client.IsPodman() {
		engineName, templates = "podman", d.templateRuntimes(ctx, project)
	}
	read := make([]*hublink.Resources, len(agents))
	slots := make(chan struct{}, resourcesAtOnce)
	var wg sync.WaitGroup
	for i, a := range agents {
		id, err := engine.IdentityOf(a.Labels)
		if err != nil || id.Project != project || id.Instance == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			read[i] = d.resourcesOf(ctx, a.ID, id.Instance, engineName, info.DefaultRuntime, templates, id.Service)
		}()
	}
	wg.Wait()
	list := []hublink.Resources{}
	for _, r := range read {
		if r != nil {
			list = append(list, *r)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Agent < list[j].Agent })
	return list, nil
}

// templateRuntimes is the runtime each template names ("" for none), from the spec snapshot `up` last applied: nil when it cannot be read.
func (d *Engine) templateRuntimes(ctx context.Context, project string) map[string]string {
	data, err := d.Spec(ctx, project)
	if err != nil {
		return nil
	}
	var snapshot stack.Snapshot
	if err := yaml.Unmarshal(data, &snapshot); err != nil || snapshot.Config == nil {
		return nil
	}
	runtimes := map[string]string{}
	for name, agent := range snapshot.Config.Agents {
		if agent.Runtime != nil {
			runtimes[name] = agent.Runtime.Name
		} else {
			runtimes[name] = ""
		}
	}
	return runtimes
}

// resourcesOf reads one agent: nil when it is gone.
func (d *Engine) resourcesOf(ctx context.Context, id, agent, engineName, defaultRuntime string, templates map[string]string, template string) *hublink.Resources {
	inspected, err := d.client.API.ContainerInspect(ctx, id)
	if err != nil || inspected.ContainerJSONBase == nil || inspected.HostConfig == nil {
		return nil
	}
	r := &hublink.Resources{Agent: agent, Runtime: runtimeOf(engineName, inspected.HostConfig.Runtime, defaultRuntime, templates, template),
		Memory: inspected.HostConfig.Memory, CPUs: float64(inspected.HostConfig.NanoCPUs) / 1e9}
	if inspected.State == nil || !inspected.State.Running {
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, statsLimit)
	defer cancel()
	stats, err := d.client.API.ContainerStats(ctx, id, false)
	if err != nil {
		return r
	}
	defer func() { _ = stats.Body.Close() }() // done with it: a failed close changes nothing
	var reading container.StatsResponse
	if err := json.NewDecoder(io.LimitReader(stats.Body, maxStats)).Decode(&reading); err == nil {
		usage := usageOf(reading)
		r.Usage = &usage
	}
	return r
}

// runtimeOf is the runtime as the hub shows it, engine/runtime: the container's, or the engine's default when it names none. Podman's Docker
// API says "oci" for every container, which names no runtime: the runtime is then the one the agent's template names in the spec snapshot
// (the default when it names none), and the engine alone when the snapshot does not say.
func runtimeOf(engineName, runtime, defaultRuntime string, templates map[string]string, template string) string {
	if named, ok := templates[template]; ok && runtime == "oci" {
		runtime = named
	}
	if runtime == "" {
		runtime = defaultRuntime
	}
	if runtime == "" || runtime == "oci" {
		return engineName
	}
	return engineName + "/" + runtime
}

// usageOf is what a reading of stats says an agent uses, counted as `docker stats` counts it: memory less the inactive files, which the
// kernel takes back when it needs them (cgroup v1's total_inactive_file, v2's inactive_file), and the CPUs used between this reading and
// the one before it, which the engine gives with it (Docker does; Podman's one reading has none).
func usageOf(s container.StatsResponse) hublink.Usage {
	memory := s.MemoryStats.Usage
	if v, ok := s.MemoryStats.Stats["total_inactive_file"]; ok && v < memory {
		memory -= v
	} else if v := s.MemoryStats.Stats["inactive_file"]; v < memory {
		memory -= v
	}
	usage := hublink.Usage{Memory: int64(memory)}
	if s.PreCPUStats.SystemUsage == 0 || s.CPUStats.SystemUsage <= s.PreCPUStats.SystemUsage {
		return usage
	}
	online := float64(s.CPUStats.OnlineCPUs)
	if online == 0 {
		online = float64(len(s.CPUStats.CPUUsage.PercpuUsage))
	}
	cpus := 0.0
	if used := s.CPUStats.CPUUsage.TotalUsage; used > s.PreCPUStats.CPUUsage.TotalUsage {
		cpus = float64(used-s.PreCPUStats.CPUUsage.TotalUsage) / float64(s.CPUStats.SystemUsage-s.PreCPUStats.SystemUsage) * online
	}
	usage.CPUs = &cpus
	return usage
}
