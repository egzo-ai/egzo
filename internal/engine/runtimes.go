// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package engine

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/docker/docker/api/types/system"
)

// Kinds of runtime egzo tells apart: a template's runtime settings depend on its kind (disk: is Kata's).
const (
	RuntimeKata   = "Kata"
	RuntimeGVisor = "gVisor"
	RuntimeSysbox = "sysbox"
)

// Runtime is an OCI runtime the engine has, by the name a container asks for it with, and what kind it is.
type Runtime struct {
	Name string
	// Kind comes from what the engine says runs it, its path or its shim type, never from its name (hosts name Kata kata,
	// kata-qemu or kata-fc): Kata, gVisor, sysbox, or the program otherwise (runc, crun). Empty when the engine says neither:
	// Docker does not report the type of a runtime run by a containerd shim, which is how Kata is registered.
	Kind    string
	Default bool
}

// Runtimes lists the engine's runtimes, by name.
func (c *Client) Runtimes(ctx context.Context) ([]Runtime, error) {
	info, err := c.API.Info(ctx)
	if err != nil {
		return nil, err
	}
	return RuntimesOf(info), nil
}

// RuntimesOf lists the runtimes of the engine's info, by name.
func RuntimesOf(info system.Info) []Runtime {
	var runtimes []Runtime
	for name, r := range info.Runtimes {
		runtimes = append(runtimes, Runtime{Name: name, Kind: runtimeKind(r), Default: name == info.DefaultRuntime})
	}
	slices.SortFunc(runtimes, func(a, b Runtime) int { return strings.Compare(a.Name, b.Name) })
	return runtimes
}

// FindRuntime is the runtime of that name, if the engine has it.
func FindRuntime(runtimes []Runtime, name string) (Runtime, bool) {
	i := slices.IndexFunc(runtimes, func(r Runtime) bool { return r.Name == name })
	if i < 0 {
		return Runtime{}, false
	}
	return runtimes[i], true
}

// RuntimeNames are the names of the runtimes, for a message.
func RuntimeNames(runtimes []Runtime) string {
	names := make([]string, len(runtimes))
	for i, r := range runtimes {
		names[i] = r.Name
	}
	return strings.Join(names, ", ")
}

// runtimeKind is what a runtime is, from its path (runc-compatible runtimes: /usr/bin/runsc) or its shim type
// (containerd-shim-kata-v2, io.containerd.kata.v2).
func runtimeKind(r system.RuntimeWithStatus) string {
	program := r.Path
	if program == "" {
		program = r.Type
	}
	program = path.Base(program)
	switch {
	case program == "." || program == "/":
		return ""
	case strings.Contains(program, "kata"):
		return RuntimeKata
	case strings.Contains(program, "runsc"):
		return RuntimeGVisor
	case strings.Contains(program, "sysbox"):
		return RuntimeSysbox
	}
	// io.containerd.runc.v2 is runc, run by containerd's shim
	if parts := strings.Split(program, "."); len(parts) == 4 && parts[0] == "io" && parts[1] == "containerd" {
		return parts[2]
	}
	return program
}
