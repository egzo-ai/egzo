// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"strings"
	"testing"
)

func TestParseProbeTellsAVMThatKeepsItsMemoryOnTheHostsSharedMemory(t *testing.T) {
	// what the probe printed under Kata 4.4.0 with reclaim_guest_freed_memory = true, default_memory 2048
	kata := parseProbe("root virtiofs\nballoon 1\nmemtotal 1999872\n")
	if !kata.sharedMemory || !kata.reclaim || kata.memory != 2048<<20 {
		t.Errorf("kata: got %+v", kata)
	}
	// without reclaim there is no balloon at all; with one that does not report free pages, bit 5 is 0
	if p := parseProbe("root virtiofs\nmemtotal 4061184\n"); !p.sharedMemory || p.reclaim || p.memory != 4096<<20 {
		t.Errorf("kata without reclaim: got %+v", p)
	}
	if p := parseProbe("root virtiofs\nballoon 0\n"); p.reclaim {
		t.Errorf("a balloon without free page reporting: got %+v", p)
	}
	if p := parseProbe("root overlay\nmemtotal 16318328\n"); p.sharedMemory {
		t.Errorf("runc: got %+v", p)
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

func TestKataMemoryLines(t *testing.T) {
	const gib = int64(1) << 30
	twoVMs := []kataTemplate{{name: "coder", runtime: "kata", memory: 4 * gib}, {name: "reviewer", runtime: "kata"}}
	reclaiming := map[string]probed{"kata": {sharedMemory: true, reclaim: true, memory: 2 * gib}}

	t.Run("a /dev/shm that holds one VM of each template is ok", func(t *testing.T) {
		lines := kataMemoryLines(twoVMs, reclaiming, 10*gib, 2*gib)
		if len(lines) != 1 || lines[0].level != "ok" {
			t.Fatalf("got %v", lines)
		}
		for _, want := range []string{"/dev/shm", "10GiB", "8GiB free", "6GiB", "coder 4GiB", "reviewer 2GiB, the runtime's default"} {
			if !strings.Contains(lines[0].text, want) {
				t.Errorf("%q does not say %q", lines[0].text, want)
			}
		}
	})

	t.Run("a /dev/shm smaller than one VM of each template is a warning", func(t *testing.T) {
		lines := kataMemoryLines(twoVMs, reclaiming, 5*gib, 0)
		if len(lines) != 1 || lines[0].level != "warn" || !strings.Contains(lines[0].text, "less than the 6GiB") {
			t.Fatalf("got %v", lines)
		}
	})

	t.Run("a runtime whose VMs do not give back what their guests free is a warning of its own", func(t *testing.T) {
		keeping := map[string]probed{"kata": {sharedMemory: true, memory: 2 * gib}}
		lines := kataMemoryLines(twoVMs, keeping, 10*gib, 0)
		if len(lines) != 2 || lines[1].level != "warn" || !strings.Contains(lines[1].text, `runtime "kata" do not give back`) {
			t.Fatalf("got %v", lines)
		}
		if strings.Contains(lines[1].text, "/dev/shm") {
			t.Errorf("the reclaim line names /dev/shm, which the size's line is about: %q", lines[1].text)
		}
	})
}
