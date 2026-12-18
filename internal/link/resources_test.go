// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/docker/docker/api/types/container"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func TestTheRuntimeIsTheContainersOrTheEnginesDefault(t *testing.T) {
	for _, c := range []struct{ engine, runtime, def, want string }{
		{"docker", "kata", "runc", "docker/kata"},
		{"docker", "", "runsc", "docker/runsc"},
		{"podman", "oci", "crun", "podman/crun"}, // Podman's Docker API says oci for its default
		{"podman", "runc", "crun", "podman/runc"},
		{"docker", "", "", "docker"},
		{"podman", "oci", "", "podman"},
	} {
		if got := runtimeOf(c.engine, c.runtime, func() string { return c.def }); got != c.want {
			t.Errorf("runtimeOf(%q, %q, %q) = %q, want %q", c.engine, c.runtime, c.def, got, c.want)
		}
	}
}

func TestAContainersRuntimeAndLimitsAreInspectedOnceAndItsUsageAtEachReading(t *testing.T) {
	var inspects, infos, stats atomic.Int32
	agent := map[string]string{engine.LabelProject: "web", engine.LabelKind: kindAgent, engine.LabelInstance: "coder-1", engine.LabelInstanceID: "01JAB3C4D5E6F7G8H9JKMNPQRS"}
	d := newHostileEngine(t).
		on("containers/json", containers(agent)).
		on("/info", func(w http.ResponseWriter, r *http.Request) {
			infos.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"DefaultRuntime":"runc"}`)
		}).
		on("/stats", func(w http.ResponseWriter, r *http.Request) {
			stats.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"memory_stats":{"usage":1048576}}`)
		}).
		on(fmt.Sprintf("/%064d/json", 0), func(w http.ResponseWriter, r *http.Request) {
			inspects.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"Id":"%064d","State":{"Running":true},"HostConfig":{"Runtime":"kata","Memory":2147483648,"NanoCpus":2000000000}}`, 0)
		}).dial()
	want := hublink.Resources{AgentID: "01JAB3C4D5E6F7G8H9JKMNPQRS", AgentName: "coder-1", Runtime: "docker/kata", Memory: 2 << 30, CPUs: 2}
	for range 3 {
		list, err := d.Resources(context.Background(), "web")
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].Usage == nil || list[0].Usage.Memory != 1<<20 {
			t.Fatalf("resources: %+v", list)
		}
		list[0].Usage = nil
		if list[0] != want {
			t.Fatalf("resources: %+v, want %+v", list[0], want)
		}
	}
	if inspects.Load() != 1 || stats.Load() != 3 || infos.Load() > 1 {
		t.Errorf("three readings made %d inspections, %d readings of stats and %d of info: want 1, 3 and at most 1", inspects.Load(), stats.Load(), infos.Load())
	}
	if len(d.limits) != 1 {
		t.Fatalf("limits kept: %v", d.limits)
	}
	d.limits["gone"] = limits{}
	if _, err := d.Resources(context.Background(), "web"); err != nil {
		t.Fatal(err)
	}
	if _, kept := d.limits["gone"]; kept {
		t.Error("the limits of a container that is no longer listed are kept")
	}
}

func TestARuntimeFromAFailedInfoIsAskedAgainAtTheNextReading(t *testing.T) {
	var infos atomic.Int32
	agent := map[string]string{engine.LabelProject: "web", engine.LabelKind: kindAgent, engine.LabelInstance: "coder-1", engine.LabelInstanceID: "01JAB3C4D5E6F7G8H9JKMNPQRS"}
	d := newHostileEngine(t).
		on("containers/json", containers(agent)).
		on("/info", func(w http.ResponseWriter, r *http.Request) {
			if infos.Add(1) == 1 {
				http.Error(w, "busy", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"DefaultRuntime":"crun"}`)
		}).
		on("/stats", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{}`)
		}).
		on(fmt.Sprintf("/%064d/json", 0), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"Id":"%064d","State":{"Running":true},"HostConfig":{"Runtime":"oci"}}`, 0)
		}).dial()
	for _, want := range []string{"docker", "docker/crun", "docker/crun"} {
		list, err := d.Resources(context.Background(), "web")
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].Runtime != want {
			t.Fatalf("resources: %+v, want runtime %q", list, want)
		}
	}
	if infos.Load() != 2 {
		t.Errorf("info asked %d times: want 2, once failed and once to cache the runtime", infos.Load())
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
