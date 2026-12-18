// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/hublink"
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
// it uses now, from one reading of the engine's stats. A container's runtime and limits never change: they are inspected once per
// container, and each later reading asks only for the stats.
func (d *Engine) Resources(ctx context.Context, project string) ([]hublink.Resources, error) {
	agents, err := d.client.API.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(
		filters.Arg("label", engine.LabelProject+"="+project), filters.Arg("label", engine.LabelKind+"="+kindAgent))})
	if err != nil {
		return nil, err
	}
	engineName := "docker"
	if d.client.IsPodman() {
		engineName = "podman"
	}
	// The engine's default runtime, asked only when a container is inspected for the first time: "" when it cannot be read.
	defaultRuntime := sync.OnceValue(func() string {
		info, err := d.client.API.Info(ctx)
		if err != nil {
			return ""
		}
		return info.DefaultRuntime
	})
	read := make([]*hublink.Resources, len(agents))
	slots := make(chan struct{}, resourcesAtOnce)
	var wg sync.WaitGroup
	listed := map[string]bool{}
	for i, a := range agents {
		id, err := engine.IdentityOf(a.Labels)
		if err != nil || id.Project != project || id.Instance == "" || id.InstanceID == "" {
			continue
		}
		listed[a.ID] = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			read[i] = d.resourcesOf(ctx, a.ID, id.InstanceID, id.Instance, a.State == container.StateRunning, engineName, defaultRuntime)
		}()
	}
	wg.Wait()
	d.mu.Lock()
	maps.DeleteFunc(d.limits, func(id string, _ limits) bool { return !listed[id] })
	d.mu.Unlock()
	list := []hublink.Resources{}
	for _, r := range read {
		if r != nil {
			list = append(list, *r)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].AgentID < list[j].AgentID })
	return list, nil
}

// limits is what a container's inspection says of it for the hub: its runtime as the hub shows it, and its memory and CPU limits.
type limits struct {
	runtime string
	memory  int64
	cpus    float64
}

// limitsOf is the container's limits, inspected the first time only: false when it is gone.
func (d *Engine) limitsOf(ctx context.Context, id, engineName string, defaultRuntime func() string) (limits, bool) {
	d.mu.Lock()
	l, ok := d.limits[id]
	d.mu.Unlock()
	if ok {
		return l, true
	}
	inspected, err := d.client.API.ContainerInspect(ctx, id)
	if err != nil || inspected.ContainerJSONBase == nil || inspected.HostConfig == nil {
		return limits{}, false
	}
	l = limits{runtime: runtimeOf(engineName, inspected.HostConfig.Runtime, defaultRuntime),
		memory: inspected.HostConfig.Memory, cpus: float64(inspected.HostConfig.NanoCPUs) / 1e9}
	if l.runtime == engineName {
		return l, true // no runtime: the engine's default could not be read, and is asked again at the next reading
	}
	d.mu.Lock()
	d.limits[id] = l
	d.mu.Unlock()
	return l, true
}

// resourcesOf reads one agent: nil when it is gone.
func (d *Engine) resourcesOf(ctx context.Context, id, agentID, agentName string, running bool, engineName string, defaultRuntime func() string) *hublink.Resources {
	l, ok := d.limitsOf(ctx, id, engineName, defaultRuntime)
	if !ok {
		return nil
	}
	r := &hublink.Resources{AgentID: agentID, AgentName: agentName, Runtime: l.runtime, Memory: l.memory, CPUs: l.cpus}
	if !running {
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

// runtimeOf is the runtime as the hub shows it, engine/runtime: the container's as the engine reports it, or the engine's default when
// it names none. Podman's Docker API says "oci" for a container that runs under Podman's default, the only one egzo lets an agent have
// there (#353).
func runtimeOf(engineName, runtime string, defaultRuntime func() string) string {
	if runtime == "" || runtime == "oci" {
		runtime = defaultRuntime()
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
