// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/go-units"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/stack"
)

// Kata's shared memory (docs/kata.md, "Host memory"). With virtio-fs, Kata's QEMU backs all of a VM's memory with a file on the host's
// /dev/shm, which the VM fills as its guest touches pages and, unless Kata reclaims what guests free, never empties until it stops. A
// /dev/shm too small for the VMs that run freezes or kills a VM when its guest touches one more page, with no OOM message anywhere.
//
// `project check` says so before it happens. A runtime is only a name to egzo, and the engine does not say what runs it, so the check
// asks the runtime itself: a probe container under each runtime a template names reads its own mounts and devices. A VM that shares its
// files over virtio-fs (its / is virtiofs) keeps its memory in /dev/shm; one with a virtio-balloon that reports free pages gives back what
// its guest frees; its MemTotal, with no limit set, is the memory of a VM whose template sets none.

// kataProbe is the probe's script: the type of its /, whether a virtio-balloon with free page reporting (feature bit 5) is there, and
// its MemTotal in KiB.
const kataProbe = `awk '$2 == "/" { print "root", $3 }' /proc/mounts
for d in /sys/bus/virtio/devices/*; do
  [ "$(cat "$d/device" 2>/dev/null)" = 0x0005 ] && echo "balloon $(cut -c6 "$d/features")"
done
awk '/^MemTotal:/ { print "memtotal", $2 }' /proc/meminfo`

// probed is what a probe found under a runtime.
type probed struct {
	sharedMemory bool  // the VM shares its files over virtio-fs, so its memory is on the host's /dev/shm
	reclaim      bool  // free page reporting: the host gets back what the guest frees
	memory       int64 // a VM's memory when its template sets none, in bytes
}

// parseProbe reads the probe's output. The VM's memory is its MemTotal rounded up to 256 MiB: the kernel keeps some of what QEMU gives.
func parseProbe(output string) probed {
	var p probed
	for _, line := range strings.Split(output, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch key {
		case "root":
			p.sharedMemory = value == "virtiofs"
		case "balloon":
			p.reclaim = p.reclaim || value == "1"
		case "memtotal":
			if kib, err := strconv.ParseInt(value, 10, 64); err == nil && kib > 0 {
				const step = 256 << 20
				p.memory = (kib<<10 + step - 1) / step * step
			}
		}
	}
	return p
}

// parseShm reads `df -Pk` of /dev/shm: the size and the use, in KiB, of its one line.
func parseShm(output string) (size, used int64, err error) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) < 2 {
		return 0, 0, fmt.Errorf("unexpected df output %q", strings.TrimSpace(output))
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 3 {
		return 0, 0, fmt.Errorf("unexpected df output %q", strings.TrimSpace(output))
	}
	size, errSize := strconv.ParseInt(fields[1], 10, 64)
	used, errUsed := strconv.ParseInt(fields[2], 10, 64)
	if errSize != nil || errUsed != nil {
		return 0, 0, fmt.Errorf("unexpected df output %q", strings.TrimSpace(output))
	}
	return size << 10, used << 10, nil
}

// kataTemplate is a template whose runtime keeps its VMs' memory on /dev/shm, with its memory (0: the runtime's default).
type kataTemplate struct {
	name, runtime string
	memory        int64
}

// checkLine is one line of a check: ok, warn or fail, and what it says.
type checkLine struct{ level, text string }

// kataMemoryLines says whether /dev/shm (shmSize bytes, shmUsed of them in use) holds one VM of each template, and, for each runtime
// that does not, that its VMs never give back what their guests free.
func kataMemoryLines(templates []kataTemplate, runtimes map[string]probed, shmSize, shmUsed int64) []checkLine {
	need := int64(0)
	parts := make([]string, len(templates))
	for i, t := range templates {
		memory, note := t.memory, ""
		if memory == 0 {
			memory, note = runtimes[t.runtime].memory, ", the runtime's default"
		}
		need += memory
		parts[i] = fmt.Sprintf("%s %s%s", t.name, units.BytesSize(float64(memory)), note)
	}
	size, free := units.BytesSize(float64(shmSize)), units.BytesSize(float64(max(0, shmSize-shmUsed)))
	var lines []checkLine
	if need > shmSize {
		lines = append(lines, checkLine{"warn", fmt.Sprintf("kata: /dev/shm on the engine's host holds %s, less than the %s one VM of each Kata "+
			"template takes (%s): Kata keeps a VM's memory there, and a VM that cannot get its memory freezes or dies with no OOM message; "+
			"make /dev/shm larger (docs/kata.md, \"Host memory\")", size, units.BytesSize(float64(need)), strings.Join(parts, "; "))})
	} else {
		lines = append(lines, checkLine{"ok", fmt.Sprintf("kata: /dev/shm on the engine's host holds %s (%s free), for the memory of every Kata VM "+
			"on it; one VM of each Kata template takes %s (%s), every other instance its template's again", size, free,
			units.BytesSize(float64(need)), strings.Join(parts, "; "))})
	}
	for _, name := range slices.Sorted(maps.Keys(runtimes)) {
		if r := runtimes[name]; r.sharedMemory && !r.reclaim {
			lines = append(lines, checkLine{"warn", fmt.Sprintf("kata: the VMs of runtime %q do not give back what their guests free "+
				"(reclaim_guest_freed_memory is not true in Kata's configuration): a VM keeps every page its guest ever touched until it "+
				"stops, up to its whole memory (docs/kata.md, \"Host memory\")", name)})
		}
	}
	return lines
}

// reportKataMemory probes every runtime a template names and, for those whose VMs keep their memory on /dev/shm, checks /dev/shm on the
// engine's host against one VM of each of their templates.
func reportKataMemory(ctx context.Context, c *engine.Client, project *config.Resolved, runtimeNames []engine.Runtime, report func(level, format string, a ...any)) {
	named := map[string]bool{}
	for _, agent := range project.Agents {
		if agent.Runtime != nil && engine.HasRuntime(runtimeNames, agent.Runtime.Name) {
			named[agent.Runtime.Name] = true
		}
	}
	for _, job := range project.Jobs {
		if job.Runtime != nil && engine.HasRuntime(runtimeNames, job.Runtime.Name) {
			named[job.Runtime.Name] = true
		}
	}
	if len(named) == 0 {
		return
	}
	image := imageRef()
	if _, err := c.API.ImageInspect(ctx, image); err != nil {
		return // not pulled yet (egzo project up pulls it): nothing to probe with, and nothing to say about it
	}
	run := func(spec stack.PrepSpec) (string, error) {
		spec.Image, spec.Timeout = image, time.Minute
		spec.Identity = engine.Identity{Project: project.Name, Service: "prep", Kind: "prep"}
		return stack.RunPrep(ctx, c, spec)
	}
	runtimes := map[string]probed{}
	for _, name := range slices.Sorted(maps.Keys(named)) {
		output, err := run(stack.PrepSpec{Runtime: name, Cmd: []string{"sh", "-c", kataProbe}})
		if err != nil {
			report("warn", "kata: runtime %q not probed: %s", name, firstLine(err.Error()))
			continue
		}
		if p := parseProbe(output); p.sharedMemory {
			runtimes[name] = p
		}
	}
	var templates []kataTemplate
	for _, name := range slices.Sorted(maps.Keys(project.Agents)) {
		agent := project.Agents[name]
		if agent.Runtime == nil {
			continue
		}
		if _, ok := runtimes[agent.Runtime.Name]; !ok {
			continue
		}
		memory, _ := units.RAMInBytes(agent.Resources.Memory) // valid, or empty: the file was checked
		templates = append(templates, kataTemplate{name: name, runtime: agent.Runtime.Name, memory: max(0, memory)})
	}
	for _, name := range slices.Sorted(maps.Keys(project.Jobs)) {
		job := project.Jobs[name]
		if job.Runtime == nil {
			continue
		}
		if _, ok := runtimes[job.Runtime.Name]; !ok {
			continue
		}
		memory, _ := units.RAMInBytes(job.Resources.Memory) // valid, or empty: the file was checked
		templates = append(templates, kataTemplate{name: fmt.Sprintf("job %q", name), runtime: job.Runtime.Name, memory: max(0, memory)})
	}
	if len(templates) == 0 {
		return
	}
	output, err := run(stack.PrepSpec{Cmd: []string{"df", "-Pk", "/shm"},
		Mounts: []stack.MountSpec{{Bind: true, Source: "/dev/shm", Target: "/shm", ReadOnly: true}}})
	if err != nil {
		report("warn", "kata: /dev/shm on the engine's host not checked: %s", firstLine(err.Error()))
		return
	}
	size, used, err := parseShm(output)
	if err != nil {
		report("warn", "kata: /dev/shm on the engine's host not checked: %s", err)
		return
	}
	for _, line := range kataMemoryLines(templates, runtimes, size, used) {
		report(line.level, "%s", line.text)
	}
}
