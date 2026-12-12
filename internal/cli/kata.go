// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/system"
	"github.com/docker/go-units"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/stack"
)

// Kata's shared memory (docs/kata.md, "Host memory"). With virtio-fs, Kata's QEMU backs all of a VM's memory with a file on the host's
// /dev/shm, which the VM fills as its guest touches pages and, unless reclaim_guest_freed_memory is on, never empties until it stops. A
// /dev/shm too small for the VMs that run freezes or kills a VM when its guest touches one more page, with no OOM message anywhere.
// `project check` says so before it happens: only for templates whose runtime the engine runs with a Kata shim, since a runtime is
// otherwise only a name to egzo (it reads its kind from the shim's path, as Docker reports it, and only to warn).

// kataDefaultMemory is Kata's default_memory as Kata ships it: a VM's memory when its template sets no resources.memory.
const kataDefaultMemory = 2048 << 20

// kataRuntimes are the engine's runtimes that run a Kata shim, by name, with the configuration file the engine passes the shim ("" when
// it passes none, and Kata reads its own default).
func kataRuntimes(info system.Info) map[string]string {
	kata := map[string]string{}
	for name, r := range info.Runtimes {
		if strings.Contains(strings.ToLower(r.Type+" "+r.Path), "kata") {
			configPath, _ := r.Options["ConfigPath"].(string)
			kata[name] = configPath
		}
	}
	return kata
}

// kataHost is what the engine's host says of Kata's memory.
type kataHost struct {
	shmSize, shmUsed int64 // /dev/shm, in bytes
	config           string
	configRead       bool
	defaultMemory    int64 // default_memory in the configuration, in bytes; 0 when it sets none
	reclaim          bool  // reclaim_guest_freed_memory = true in the configuration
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

// parseKataConfig reads default_memory (MiB) and reclaim_guest_freed_memory from the lines of Kata's configuration that set them.
func parseKataConfig(output string) (defaultMemory int64, reclaim bool) {
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value, _, _ = strings.Cut(value, "#")
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "default_memory":
			if mib, err := strconv.ParseInt(value, 10, 64); err == nil && mib > 0 {
				defaultMemory = mib << 20
			}
		case "reclaim_guest_freed_memory":
			reclaim = value == "true"
		}
	}
	return defaultMemory, reclaim
}

// kataTemplate is a template that runs under Kata, with its memory (0: the VM's default).
type kataTemplate struct {
	name   string
	memory int64
}

// checkLine is one line of a check: ok, warn or fail, and what it says.
type checkLine struct{ level, text string }

// kataMemoryLines says whether /dev/shm holds one VM of each Kata template, and whether Kata gives back what its guests free.
func kataMemoryLines(templates []kataTemplate, host kataHost) []checkLine {
	vmDefault, from := host.defaultMemory, "default_memory"
	if vmDefault == 0 {
		vmDefault, from = kataDefaultMemory, "Kata's default"
	}
	need := int64(0)
	parts := make([]string, len(templates))
	for i, t := range templates {
		memory, note := t.memory, ""
		if memory == 0 {
			memory, note = vmDefault, ", "+from
		}
		need += memory
		parts[i] = fmt.Sprintf("%s %s%s", t.name, units.BytesSize(float64(memory)), note)
	}
	size, free := units.BytesSize(float64(host.shmSize)), units.BytesSize(float64(max(0, host.shmSize-host.shmUsed)))
	var lines []checkLine
	if need > host.shmSize {
		lines = append(lines, checkLine{"warn", fmt.Sprintf("kata: /dev/shm on the engine's host holds %s, less than the %s one VM of each Kata "+
			"template takes (%s): Kata keeps a VM's memory there, and a VM that cannot get its memory freezes or dies with no OOM message; "+
			"make /dev/shm larger (docs/kata.md, \"Host memory\")", size, units.BytesSize(float64(need)), strings.Join(parts, "; "))})
	} else {
		lines = append(lines, checkLine{"ok", fmt.Sprintf("kata: /dev/shm on the engine's host holds %s (%s free), for the memory of every Kata VM "+
			"on it; one VM of each Kata template takes %s (%s), every other instance its template's again", size, free,
			units.BytesSize(float64(need)), strings.Join(parts, "; "))})
	}
	if host.configRead && !host.reclaim {
		lines = append(lines, checkLine{"warn", fmt.Sprintf("kata: %s does not set reclaim_guest_freed_memory = true: a VM keeps every page its "+
			"guest ever touched until it stops, up to its whole memory (docs/kata.md, \"Host memory\")", host.config)})
	}
	return lines
}

// reportKataMemory checks the host's /dev/shm, and Kata's configuration when the engine names it, for the templates that run under Kata.
func reportKataMemory(ctx context.Context, c *engine.Client, project *config.Resolved, report func(level, format string, a ...any)) {
	info, err := c.API.Info(ctx)
	if err != nil {
		return // reportRuntimes said the engine cannot be asked
	}
	kata := kataRuntimes(info)
	var templates []kataTemplate
	configs := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(project.Agents)) {
		agent := project.Agents[name]
		if agent.Runtime == nil {
			continue
		}
		configPath, ok := kata[agent.Runtime.Name]
		if !ok {
			continue
		}
		memory, _ := units.RAMInBytes(agent.Resources.Memory) // valid, or empty: the file was checked
		templates = append(templates, kataTemplate{name: name, memory: max(0, memory)})
		if configPath != "" {
			configs[configPath] = true
		}
	}
	if len(templates) == 0 {
		return
	}
	image := imageRef()
	if _, err := c.API.ImageInspect(ctx, image); err != nil {
		report("warn", "kata: /dev/shm on the engine's host not checked: %s is not available locally (egzo project up pulls it)", image)
		return
	}
	read := func(source, target string, cmd ...string) (string, error) {
		return stack.RunPrep(ctx, c, stack.PrepSpec{
			Image: image, Cmd: cmd,
			Mounts:   []stack.MountSpec{{Bind: true, Source: source, Target: target, ReadOnly: true}},
			Identity: engine.Identity{Project: project.Name, Service: "prep", Kind: "prep"},
			Timeout:  time.Minute,
		})
	}
	output, err := read("/dev/shm", "/shm", "df", "-Pk", "/shm")
	if err != nil {
		report("warn", "kata: /dev/shm on the engine's host not checked: %s", firstLine(err.Error()))
		return
	}
	var host kataHost
	if host.shmSize, host.shmUsed, err = parseShm(output); err != nil {
		report("warn", "kata: /dev/shm on the engine's host not checked: %s", err)
		return
	}
	// Kata's configuration, when the engine names one file for all its Kata runtimes: what it says of every VM. Unread, nothing is said.
	if len(configs) == 1 {
		for configPath := range configs {
			if !path.IsAbs(configPath) {
				break
			}
			// a file that sets neither line is Kata's defaults (grep finds nothing); one that cannot be read says nothing
			output, err := read(path.Dir(configPath), "/kata", "sh", "-c",
				`test -r "$1" || exit 3; grep -E '^[[:space:]]*(default_memory|reclaim_guest_freed_memory)[[:space:]]*=' "$1" || true`,
				"sh", path.Join("/kata", path.Base(configPath)))
			if err == nil {
				host.config, host.configRead = configPath, true
				host.defaultMemory, host.reclaim = parseKataConfig(output)
			}
		}
	}
	for _, line := range kataMemoryLines(templates, host) {
		report(line.level, "%s", line.text)
	}
}
