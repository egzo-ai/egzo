// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"strings"
	"testing"

	"github.com/docker/docker/api/types/system"
)

func TestKataRuntimesAreTheOnesThatRunAKataShim(t *testing.T) {
	info := system.Info{Runtimes: map[string]system.RuntimeWithStatus{
		"runc":  {Runtime: system.Runtime{Path: "runc"}},
		"runsc": {Runtime: system.Runtime{Path: "/usr/bin/runsc"}},
		"kata": {Runtime: system.Runtime{Type: "/opt/kata/runtime-rs/bin/containerd-shim-kata-v2",
			Options: map[string]any{"ConfigPath": "/opt/kata/share/defaults/kata-containers/runtime-rs/configuration-qemu-runtime-rs.toml"}}},
		"vm": {Runtime: system.Runtime{Type: "io.containerd.kata.v2"}},
	}}
	got := kataRuntimes(info)
	if len(got) != 2 {
		t.Fatalf("got %v, want kata and vm", got)
	}
	if got["kata"] != "/opt/kata/share/defaults/kata-containers/runtime-rs/configuration-qemu-runtime-rs.toml" || got["vm"] != "" {
		t.Errorf("configuration paths: got %v", got)
	}
}

func TestParseShmReadsTheSizeAndTheUseOfDf(t *testing.T) {
	size, used, err := parseShm("Filesystem     1024-blocks    Used Available Capacity Mounted on\nshm                5976064 5242880    733184      88% /shm\n")
	if err != nil {
		t.Fatal(err)
	}
	if size != 5976064<<10 || used != 5242880<<10 {
		t.Errorf("got %d, %d", size, used)
	}
	if _, _, err := parseShm("df: /shm: No such file or directory"); err == nil {
		t.Error("an output with no line of figures is an error")
	}
}

func TestParseKataConfigReadsTheMemoryAndTheReclaim(t *testing.T) {
	memory, reclaim := parseKataConfig("default_memory = 4096\n  reclaim_guest_freed_memory = true # give back what the guest frees\n")
	if memory != 4096<<20 || !reclaim {
		t.Errorf("got %d, %v", memory, reclaim)
	}
	if memory, reclaim := parseKataConfig(""); memory != 0 || reclaim {
		t.Errorf("a configuration that sets neither: got %d, %v", memory, reclaim)
	}
	if _, reclaim := parseKataConfig("reclaim_guest_freed_memory = false\n"); reclaim {
		t.Error("false is no reclaim")
	}
}

func TestKataMemoryLines(t *testing.T) {
	const gib = int64(1) << 30
	twoVMs := []kataTemplate{{name: "coder", memory: 4 * gib}, {name: "reviewer"}}

	t.Run("a /dev/shm that holds one VM of each template is ok", func(t *testing.T) {
		lines := kataMemoryLines(twoVMs, kataHost{shmSize: 10 * gib, shmUsed: 2 * gib, configRead: true, reclaim: true})
		if len(lines) != 1 || lines[0].level != "ok" {
			t.Fatalf("got %v", lines)
		}
		for _, want := range []string{"/dev/shm", "10GiB", "8GiB free", "6GiB", "coder 4GiB", "reviewer 2GiB, Kata's default"} {
			if !strings.Contains(lines[0].text, want) {
				t.Errorf("%q does not say %q", lines[0].text, want)
			}
		}
	})

	t.Run("a /dev/shm smaller than one VM of each template is a warning", func(t *testing.T) {
		lines := kataMemoryLines(twoVMs, kataHost{shmSize: 5 * gib})
		if len(lines) != 1 || lines[0].level != "warn" || !strings.Contains(lines[0].text, "less than the 6GiB") {
			t.Fatalf("got %v", lines)
		}
	})

	t.Run("the configuration's default_memory is a VM's memory when its template sets none", func(t *testing.T) {
		lines := kataMemoryLines(twoVMs, kataHost{shmSize: 7 * gib, configRead: true, defaultMemory: 4 * gib, reclaim: true})
		if lines[0].level != "warn" || !strings.Contains(lines[0].text, "reviewer 4GiB, default_memory") {
			t.Fatalf("got %v", lines)
		}
	})

	t.Run("a configuration without reclaim is a warning, one that was not read says nothing", func(t *testing.T) {
		lines := kataMemoryLines(twoVMs, kataHost{shmSize: 10 * gib, config: "/etc/kata.toml", configRead: true})
		if len(lines) != 2 || lines[1].level != "warn" || !strings.Contains(lines[1].text, "/etc/kata.toml does not set reclaim_guest_freed_memory") {
			t.Fatalf("got %v", lines)
		}
		if strings.Contains(lines[1].text, "/dev/shm") {
			t.Errorf("the reclaim line names /dev/shm, which the size's line is about: %q", lines[1].text)
		}
		if lines := kataMemoryLines(twoVMs, kataHost{shmSize: 10 * gib}); len(lines) != 1 {
			t.Errorf("an unread configuration: got %v", lines)
		}
	})
}
