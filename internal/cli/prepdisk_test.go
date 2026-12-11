// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/internal/stack"
)

func TestTheDiskHelperMakesRegistersAndForgetsDiskImages(t *testing.T) {
	images, registry := t.TempDir(), t.TempDir()
	var owners []string
	fakeMkfs := func(image, owner string, dirs []string) error { owners = append(owners, owner); return nil }
	run := func(job stack.DiskJob) string {
		t.Helper()
		var out bytes.Buffer
		if err := runDiskJob(job, images, registry, fakeMkfs, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	home := stack.DiskEntry{Name: "p_coder-1-home", Key: stack.DiskKey("/v/p_coder-1-home/_data")}
	device := "/v/p_disks/_data/p_coder-1-home.img"

	make := home
	make.Do = "make"
	if out := run(stack.DiskJob{Size: 8 << 30, Owner: "1000:1000", Images: "/v/p_disks/_data", Disks: []stack.DiskEntry{make}}); out != "made p_coder-1-home\nleft 1\n" {
		t.Fatalf("make said %q", out)
	}
	info, err := os.Stat(filepath.Join(images, "p_coder-1-home.img"))
	if err != nil || info.Size() != 8<<30 {
		t.Fatalf("the image is %v, %v: want a sparse file of the size", info, err)
	}
	if len(owners) != 1 || owners[0] != "1000:1000" {
		t.Fatalf("mkfs ran for %v", owners)
	}
	registration := filepath.Join(registry, home.Key, "mountInfo.json")
	if data, err := os.ReadFile(registration); err != nil || string(data) != string(stack.DiskRegistration(device)) {
		t.Fatalf("registration %q, %v", data, err)
	}

	register := home
	register.Do = "register"
	if out := run(stack.DiskJob{Images: "/v/p_disks/_data", Disks: []stack.DiskEntry{register}}); out != "present p_coder-1-home\nleft 1\n" {
		t.Fatalf("register said %q", out)
	}
	_ = os.RemoveAll(filepath.Join(registry, home.Key)) // as a restart of the host does
	if out := run(stack.DiskJob{Images: "/v/p_disks/_data", Disks: []stack.DiskEntry{register}}); out != "registered p_coder-1-home\nleft 1\n" {
		t.Fatalf("register said %q", out)
	}
	other := stack.DiskEntry{Name: "p_ws.repo.clone.coder-1", Key: stack.DiskKey("/v/x/_data"), Do: "register"}
	if out := run(stack.DiskJob{Disks: []stack.DiskEntry{other}}); out != "left 1\n" {
		t.Fatalf("a volume with no image is no disk, and is not registered: %q", out)
	}
	if _, err := os.Stat(filepath.Join(registry, other.Key)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a volume with no image got a registration: %v", err)
	}

	forget := home
	forget.Do = "forget"
	if out := run(stack.DiskJob{Disks: []stack.DiskEntry{forget}}); out != "forgot p_coder-1-home\nleft 0\n" {
		t.Fatalf("forget said %q", out)
	}
	if _, err := os.Stat(filepath.Join(registry, home.Key)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the registration is still there: %v", err)
	}
	if out := run(stack.DiskJob{Disks: []stack.DiskEntry{forget}}); out != "left 0\n" {
		t.Fatalf("forgetting what is gone said %q", out)
	}
}

func TestADiskThatCannotBeMadeLeavesNothingAndSaysWhy(t *testing.T) {
	images, registry := t.TempDir(), t.TempDir()
	failing := func(image, owner string, dirs []string) error { return errors.New("no mkfs.ext4\nhere") }
	entry := stack.DiskEntry{Name: "p_coder-1-home", Key: stack.DiskKey("/v/_data"), Do: "make"}
	var out bytes.Buffer
	if err := runDiskJob(stack.DiskJob{Size: 1 << 20, Owner: "0:0", Disks: []stack.DiskEntry{entry}}, images, registry, failing, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "failed p_coder-1-home no mkfs.ext4 here\n") {
		t.Fatalf("said %q", out.String())
	}
	left, _ := filepath.Glob(filepath.Join(images, "*"))
	registered, _ := filepath.Glob(filepath.Join(registry, "*"))
	if len(left) != 0 || len(registered) != 0 {
		t.Fatalf("left %v and %v", left, registered)
	}
}

func TestTheDiskHelperRefusesNamesThatAreNotPlainFileNames(t *testing.T) {
	for _, entry := range []stack.DiskEntry{{Name: "../etc", Do: "forget"}, {Name: "v", Key: "../x", Do: "forget"}, {Name: "..", Do: "forget"}} {
		if err := runDiskJob(stack.DiskJob{Disks: []stack.DiskEntry{entry}}, t.TempDir(), t.TempDir(), nil, &bytes.Buffer{}); err == nil {
			t.Errorf("%+v was accepted", entry)
		}
	}
}
