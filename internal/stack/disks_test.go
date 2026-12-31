// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"encoding/json"
	"testing"
)

func TestADiskKeyIsTheMountpointInPaddedURLSafeBase64AsKataReadsIt(t *testing.T) {
	// printf %s "$MP" | base64 -w0 | tr '+/' '-_'
	got := DiskKey("/var/lib/docker/volumes/p_coder-1-home/_data")
	if want := "L3Zhci9saWIvZG9ja2VyL3ZvbHVtZXMvcF9jb2Rlci0xLWhvbWUvX2RhdGE="; got != want {
		t.Fatalf("DiskKey = %q, want %q", got, want)
	}
	if got := DiskKey("/a?>"); got != "L2E_Pg==" {
		t.Fatalf("DiskKey = %q: the URL-safe alphabet, with padding", got)
	}
}

func TestADiskRegistrationNamesTheImageAsAnExt4DirectVolume(t *testing.T) {
	var got map[string]string
	if err := json.Unmarshal(DiskRegistration("/var/lib/docker/volumes/p_disks/_data/v.img"), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"volume-type": "directvol", "device": "/var/lib/docker/volumes/p_disks/_data/v.img", "fstype": "ext4"}
	if len(got) != len(want) {
		t.Fatalf("registration = %v", got)
	}
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("registration = %v, want %v", got, want)
		}
	}
}

func TestAVolumeIsOnADiskWhenItIsTheRootOfAnExt4Filesystem(t *testing.T) {
	kata := "85 77 8:0 / /home/agent rw,relatime master:23 - ext4 /dev/sda rw\n" +
		"86 77 0:40 / /workspace/data rw,relatime - virtiofs kataShared rw\n"
	runc := "413 398 253:1 /var/lib/docker/volumes/kt-vol/_data /home/agent rw,relatime master:1 - ext4 /dev/vda1 rw,discard\n"
	for _, c := range []struct {
		mountinfo, target string
		want              bool
	}{
		{kata, "/home/agent", true},
		{kata, "/workspace/data", false}, // shared over virtio-fs
		{kata, "/workspace/repo", false}, // not mounted at all
		{runc, "/home/agent", false},     // a folder of the host's ext4, bind-mounted
	} {
		if got := OnDisk(c.mountinfo, c.target); got != c.want {
			t.Errorf("OnDisk(%q, %q) = %v, want %v", c.mountinfo, c.target, got, c.want)
		}
	}
}

func TestAnInstancesOwnVolumeIsItsHome(t *testing.T) {
	observed := Observed{Resources: []Resource{
		{Type: "volume", Name: "p_coder-1-home", Instance: "coder-1", Kind: kindAgent},
		{Type: "volume", Name: "p_ws.repo.wt.coder-1", Instance: "coder-1", Kind: kindWorkspace, Workspace: "repo"},
		{Type: "volume", Name: "p_ws.tree.wt.coder-1", Instance: "coder-1", Kind: kindWorkspace, Workspace: "tree"},
		{Type: "volume", Name: "p_ws.repo.wt.coder-2", Instance: "coder-2", Kind: kindWorkspace, Workspace: "repo"},
		{Type: "volume", Name: "p_ws.data", Kind: kindWorkspace, Workspace: "data"},
	}}
	got := ownVolumes(observed, "p", "coder-1")
	if len(got) != 1 || got[0] != "p_coder-1-home" {
		t.Fatalf("ownVolumes = %v", got)
	}
}

func TestAnImageGoesOnlyWithAVolumeThatWasRemoved(t *testing.T) {
	keys := map[string]string{"p_coder-1-home": "a", "p_ws.repo.clone.coder-1": "b"}
	stillThere := map[string]bool{"p_ws.repo.clone.coder-1": true} // a stray container mounts it, and its removal failed
	gone := removedOnly(keys, func(name string) bool { return stillThere[name] })
	if len(gone) != 1 || gone["p_coder-1-home"] != "a" {
		t.Fatalf("removedOnly = %v: the clone's files are still in its image", gone)
	}
}

func TestTheMountpointOfAVolumeThatIsGoneIsToldFromAnother(t *testing.T) {
	got, ok := siblingMountpoint("/var/lib/docker/volumes/p_disks/_data", "p_disks", "p_a-home")
	if !ok || got != "/var/lib/docker/volumes/p_a-home/_data" {
		t.Errorf("mountpoint = %q, %v", got, ok)
	}
	if got, ok := siblingMountpoint("/mnt/elsewhere", "p_disks", "p_a-home"); ok {
		t.Errorf("a mountpoint that does not name its volume gave %q", got)
	}
}
