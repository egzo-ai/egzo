// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package engine

import (
	"testing"

	"github.com/docker/docker/api/types/system"
)

func TestARuntimesKindComesFromWhatRunsItNotItsName(t *testing.T) {
	for _, c := range []struct {
		runtime system.Runtime
		want    string
	}{
		{system.Runtime{Path: "runc"}, "runc"},
		{system.Runtime{Path: "/usr/bin/crun"}, "crun"},
		{system.Runtime{Path: "/usr/local/bin/runsc"}, RuntimeGVisor},
		{system.Runtime{Path: "/usr/bin/sysbox-runc"}, RuntimeSysbox},
		{system.Runtime{Path: "/usr/bin/kata-runtime"}, RuntimeKata},
		{system.Runtime{Type: "/opt/kata/runtime-rs/bin/containerd-shim-kata-v2"}, RuntimeKata},
		{system.Runtime{Type: "io.containerd.kata.v2"}, RuntimeKata},
		{system.Runtime{Type: "io.containerd.runc.v2"}, "runc"},
		{system.Runtime{}, ""}, // Docker does not report a shim's type
	} {
		if got := runtimeKind(system.RuntimeWithStatus{Runtime: c.runtime}); got != c.want {
			t.Errorf("%+v: %q, want %q", c.runtime, got, c.want)
		}
	}
}
