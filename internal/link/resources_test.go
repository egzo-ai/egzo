// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"math"
	"testing"

	"github.com/docker/docker/api/types/container"
)

func TestTheRuntimeIsTheContainersOrTheEnginesDefault(t *testing.T) {
	templates := map[string]string{"vm": "kata", "plain": ""}
	for _, c := range []struct{ engine, runtime, def, template, want string }{
		{"docker", "kata", "runc", "plain", "docker/kata"},
		{"docker", "", "runc", "vm", "docker/runc"}, // Docker names the container's own: the snapshot is not asked
		{"docker", "", "runsc", "", "docker/runsc"},
		{"podman", "oci", "crun", "vm", "podman/kata"}, // Podman's Docker API names no runtime: the template's
		{"podman", "oci", "crun", "plain", "podman/crun"},
		{"podman", "oci", "crun", "gone", "podman"}, // a template the snapshot does not have
		{"docker", "", "", "", "docker"},
	} {
		if got := runtimeOf(c.engine, c.runtime, c.def, templates, c.template); got != c.want {
			t.Errorf("runtimeOf(%q, %q, %q, %q) = %q, want %q", c.engine, c.runtime, c.def, c.template, got, c.want)
		}
	}
	if got := runtimeOf("podman", "oci", "crun", nil, "vm"); got != "podman" {
		t.Errorf("no snapshot: %q", got)
	}
}

func TestMemoryInUseLeavesOutTheInactiveFilesAsDockerStatsDoes(t *testing.T) {
	var s container.StatsResponse
	s.MemoryStats = container.MemoryStats{Usage: 300 << 20, Stats: map[string]uint64{"inactive_file": 100 << 20}}
	if got := usageOf(s).Memory; got != 200<<20 {
		t.Errorf("cgroup v2: %d", got)
	}
	s.MemoryStats.Stats = map[string]uint64{"total_inactive_file": 50 << 20, "inactive_file": 100 << 20}
	if got := usageOf(s).Memory; got != 250<<20 {
		t.Errorf("cgroup v1: %d", got)
	}
	s.MemoryStats.Stats = map[string]uint64{"inactive_file": 400 << 20}
	if got := usageOf(s).Memory; got != 300<<20 {
		t.Errorf("more inactive than in use is not taken off: %d", got)
	}
	s.MemoryStats.Stats = nil
	if got := usageOf(s).Memory; got != 300<<20 {
		t.Errorf("no stats (Podman): %d", got)
	}
}

func TestCPUsInUseAreBetweenTheReadingAndTheOneBeforeIt(t *testing.T) {
	var s container.StatsResponse
	// the reading of a busy loop held to one CPU, taken by Docker on a machine with 4: 1s of CPU over 4s of the machine's
	s.CPUStats.CPUUsage.TotalUsage, s.PreCPUStats.CPUUsage.TotalUsage = 3_000_000_000, 2_000_000_000
	s.CPUStats.SystemUsage, s.PreCPUStats.SystemUsage = 14_000_000_000, 10_000_000_000
	s.CPUStats.OnlineCPUs = 4
	if got := usageOf(s).CPUs; got == nil || math.Abs(*got-1) > 1e-9 {
		t.Errorf("busy: %v", got)
	}
	s.CPUStats.OnlineCPUs, s.CPUStats.CPUUsage.PercpuUsage = 0, []uint64{1, 2, 3, 4, 5, 6, 7, 8}
	if got := usageOf(s).CPUs; got == nil || math.Abs(*got-2) > 1e-9 {
		t.Errorf("CPUs counted from the per-CPU usage when the engine does not say how many are online: %v", got)
	}
	s.CPUStats.CPUUsage.TotalUsage = s.PreCPUStats.CPUUsage.TotalUsage
	if got := usageOf(s).CPUs; got == nil || *got != 0 {
		t.Errorf("idle: %v", got)
	}
	s.PreCPUStats = container.CPUStats{}
	if got := usageOf(s).CPUs; got != nil {
		t.Errorf("no reading before it (Podman's stream=false) says nothing of the CPU: %v", *got)
	}
}
