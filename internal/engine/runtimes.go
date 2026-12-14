// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package engine

import (
	"context"
	"slices"
	"strings"

	"github.com/docker/docker/api/types/system"
)

// Runtime is an OCI runtime the engine has, by the name a container asks for it with.
type Runtime struct {
	Name    string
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
	for name := range info.Runtimes {
		runtimes = append(runtimes, Runtime{Name: name, Default: name == info.DefaultRuntime})
	}
	slices.SortFunc(runtimes, func(a, b Runtime) int { return strings.Compare(a.Name, b.Name) })
	return runtimes
}

// HasRuntime says whether the engine has a runtime of that name.
func HasRuntime(runtimes []Runtime, name string) bool {
	return slices.ContainsFunc(runtimes, func(r Runtime) bool { return r.Name == name })
}

// RuntimeNames are the names of the runtimes, for a message.
func RuntimeNames(runtimes []Runtime) string {
	names := make([]string, len(runtimes))
	for i, r := range runtimes {
		names[i] = r.Name
	}
	return strings.Join(names, ", ")
}

// PodmanIgnoresRuntime is why egzo refuses a template's or a job template's runtime on Podman: its Docker API drops the runtime a
// container asks for, and the container would run under the default one. #353 lifts this once Podman releases containers/podman#30082.
const PodmanIgnoresRuntime = "Podman's Docker API ignores a container's runtime (containers/podman#30082): the container would run under the default runtime"
