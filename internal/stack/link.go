// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/docker/docker/api/types/mount"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/hublink"
)

// Where the link sidecar keeps things, and where it finds the engine.
const (
	LinkEngineSocket = "/run/engine.sock"
	linkState        = "/var/lib/egzo/link"
	linkMemory       = 256 << 20
	linkPids         = 256
	defaultSocket    = "/var/run/docker.sock"
)

// LinkReport is the key of the link's line in what Rows is given to report: not a name an instance can have.
const LinkReport = "the link"

// LinkSocket is the engine's socket as the link gets it: its path on the engine's host, and the group that may open it.
type LinkSocket struct {
	Path  string
	Group string
}

// FindLinkSocket learns what the link needs of the engine's socket. Only the engine's host can say: the CLI may be on another
// machine. So a throwaway container mounts the socket and reads its group. A socket that is not at the path fails here, before
// anything is changed.
func FindLinkSocket(ctx context.Context, c *engine.Client, image string) (LinkSocket, error) {
	socket := LinkSocket{Path: socketPath(c)}
	if c.IsRootless() {
		return socket, nil // the invoking user owns the socket, and is root in the container's namespace
	}
	if err := ensureImage(ctx, c, image); err != nil {
		return socket, err
	}
	out, err := RunPrep(ctx, c, PrepSpec{
		Image:    image,
		Cmd:      []string{"/egzo", "link", "socket-group", LinkEngineSocket},
		Mounts:   []MountSpec{{Source: socket.Path, Target: LinkEngineSocket, Bind: true}},
		Identity: engine.Identity{Project: "egzo-system-check", Service: "linkprobe", Kind: "prep"},
		Timeout:  time.Minute,
	})
	if err != nil {
		return socket, fmt.Errorf("the link needs the engine's socket at %s on the engine's host: %w", socket.Path, err)
	}
	socket.Group = strings.TrimSpace(out)
	return socket, nil
}

func socketPath(c *engine.Client) string {
	if host := c.API.DaemonHost(); strings.HasPrefix(host, "unix://") {
		return strings.TrimPrefix(host, "unix://")
	}
	return defaultSocket
}

// observedLinkSocket is what the running link was given. A dry run changes nothing, so it asks no container, and compares what
// exists with itself: a link that is not there yet would be created whatever its socket is.
func observedLinkSocket(ctx context.Context, c *engine.Client, project string) LinkSocket {
	socket := LinkSocket{Path: socketPath(c)}
	inspected, err := c.API.ContainerInspect(ctx, project+"-link-1")
	if err != nil {
		return socket
	}
	return linkSocketOf(socket, inspected.Config.User, inspected.HostConfig.Mounts)
}

// linkSocketOf reads a link's user and mounts, the reverse of linkUser and desireLink.
func linkSocketOf(socket LinkSocket, user string, mounts []mount.Mount) LinkSocket {
	if _, group, ok := strings.Cut(user, ":"); ok && user != "0:0" {
		socket.Group = group
	}
	for _, m := range mounts {
		if m.Target == LinkEngineSocket {
			socket.Path = m.Source
		}
	}
	return socket
}

// linkUser is who the link runs as: the sidecars' unprivileged user, in the group of the socket. Primary, not supplementary: that
// is the one form every runtime honours.
func linkUser(socket LinkSocket) string {
	if socket.Group == "" {
		return "0:0" // a rootless engine: root in the container is the user who owns the engine
	}
	return "65532:" + socket.Group
}

// hubOnLocalhost says whether the project names its hub as localhost, which inside the link's container is not the host.
func hubOnLocalhost(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && strings.EqualFold(u.Hostname(), "localhost")
}

func desireLink(project *config.Resolved, in Inputs, identity engine.Identity) (NetworkSpec, VolumeSpec, ContainerSpec, error) {
	network := NetworkSpec{Name: project.Name + "_link", Identity: identity}
	state := VolumeSpec{Name: project.Name + "_link", Identity: identity}
	env := []string{"EGZO_PROJECT=" + project.Name, "EGZO_HUB=" + project.Hub.URL}
	if len(project.FeaturesOff) > 0 {
		env = append(env, "EGZO_FEATURES_OFF="+strings.Join(project.FeaturesOff, ","))
	}
	if project.Hub.CA != "" {
		ca, err := config.ReadUpstreamCA(project.Hub.CA)
		if err != nil {
			return network, state, ContainerSpec{}, fmt.Errorf("hub.ca: %w", err)
		}
		env = append(env, "EGZO_HUB_CA="+string(ca))
	}
	var extraHosts []string
	if in.LinkHostGateway && hubOnLocalhost(project.Hub.URL) {
		extraHosts = []string{"localhost:host-gateway"}
	}
	return network, state, ContainerSpec{
		Name:         project.Name + "-link-1",
		Image:        in.Image,
		Cmd:          []string{"/egzo", "link"},
		User:         linkUser(in.LinkSocket),
		OwnedVolumes: []string{state.Name},
		Memory:       linkMemory,
		MemorySwap:   linkMemory,
		PidsLimit:    linkPids,
		Env:          env,
		ExtraHosts:   extraHosts,
		Mounts: []MountSpec{
			{Source: state.Name, Target: linkState},
			{Source: in.LinkSocket.Path, Target: LinkEngineSocket, Bind: true},
		},
		Tmpfs:          map[string]string{"/tmp": sidecarTmpfs, "/run": sidecarTmpfsRun, "/run/egzo": sidecarTmpfsState},
		Network:        network.Name,
		Restart:        "unless-stopped", // it comes back locked, which says what to do where a stopped container says nothing
		Healthcheck:    []string{"/egzo", "link", "--healthcheck"},
		ReadonlyRootfs: true,
		Sysctls:        sidecarSysctls(),
		Identity:       identity,
	}, nil
}

// LinkUnlock is what `up` hands the link through stdin, so it is never in `inspect`.
type LinkUnlock struct {
	SecretKey string
	Proxy     string // a company proxy, which may hold credentials
}

func linkRequest(ctx context.Context, c *engine.Client, project, method, path string, body []byte) ([]byte, error) {
	result, err := SidecarRequest(ctx, c, project+"-link-1", "link", method, path, body)
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, fmt.Errorf("%s", strings.TrimSpace(string(result.Stderr)))
	}
	return result.Stdout, nil
}

// LinkStatus asks the link where it stands. wait, when not zero, lets a link that has just started get its first answer.
func LinkStatus(ctx context.Context, c *engine.Client, project string, wait time.Duration) (hublink.Status, error) {
	var status hublink.Status
	reply, err := linkRequest(ctx, c, project, "GET", "/status?settle="+wait.String(), nil)
	if err != nil {
		return status, err
	}
	return status, json.Unmarshal(reply, &status)
}

// settleLink is how long `up` waits for the link's first answer. `up` never waits for a person.
const settleLink = 5 * time.Second

// unlockLink gives the link the secret key and says where it stands.
func unlockLink(ctx context.Context, c *engine.Client, project, secretKey string, out, warnings io.Writer) error {
	body, _ := json.Marshal(LinkUnlock{SecretKey: secretKey, Proxy: os.Getenv("HTTPS_PROXY")})
	if _, err := linkRequest(ctx, c, project, "PUT", "/unlock", body); err != nil {
		return fmt.Errorf("the link: %w", err)
	}
	status, err := LinkStatus(ctx, c, project, settleLink)
	if err != nil {
		return fmt.Errorf("the link: %w", err)
	}
	line := "link: " + status.Text()
	switch status.State {
	case hublink.StateApproved, hublink.StateUnregistered:
		fmt.Fprintln(out, line)
	default:
		fmt.Fprintln(warnings, "warning: "+line) // the project runs without the hub
	}
	return nil
}

// LinkRegistration is what `egzo project register` hands the link through stdin, so that the code is never in `inspect`, in `ps` or in a
// command line.
type LinkRegistration struct {
	Code string
}

// RegisterLink has the link present a code to its hub, and says what the hub answered. A project that was registered already stays as it
// was.
func RegisterLink(ctx context.Context, c *engine.Client, project, code string) (hublink.Status, error) {
	var status hublink.Status
	body, _ := json.Marshal(LinkRegistration{Code: code})
	reply, err := linkRequest(ctx, c, project, "PUT", "/register", body)
	if err != nil {
		return status, err
	}
	return status, json.Unmarshal(reply, &status)
}

// RekeyLink moves the link's key to another secret key, for `egzo project rotate-ca`.
func RekeyLink(ctx context.Context, c *engine.Client, project, secretKey string) error {
	body, _ := json.Marshal(LinkUnlock{SecretKey: secretKey})
	_, err := linkRequest(ctx, c, project, "PUT", "/rekey", body)
	return err
}

// unlink tells the hub to forget the project, through the link, when the link runs. Never fatal: the project is going either way.
func unlink(ctx context.Context, c *engine.Client, observed Observed, out io.Writer) {
	for _, r := range observed.Resources {
		if r.Type != "container" || r.Kind != kindLink || r.State != "running" {
			continue
		}
		project := strings.TrimSuffix(r.Name, "-link-1")
		state, err := linkRequest(ctx, c, project, "POST", "/unlink", nil)
		if err != nil {
			fmt.Fprintf(out, "warning: the hub was not told: %v\n", err)
			continue
		}
		switch string(state) {
		case hublink.StateUnregistered:
			fmt.Fprintln(out, "link: this project was not registered on the hub")
		case hublink.StateRevoked:
			fmt.Fprintln(out, "link: the hub revoked this project, and keeps that until an operator forgets it")
		default:
			fmt.Fprintln(out, "link: the hub has forgotten this project")
		}
	}
}

// SetPreviewTemplate tells the control sidecar what a preview's address is. Empty says no hub serves the project.
func SetPreviewTemplate(ctx context.Context, c *engine.Client, project, template string) error {
	_, err := ControlRequest(ctx, c, project, "PUT", "/v1/preview-template", []byte(template))
	return err
}

// removeLinkVolume removes the link's key when `hub:` is gone: a project linked again is a new project on the hub.
func removeLinkVolume(ctx context.Context, c *engine.Client, observed Observed, out io.Writer) error {
	for _, r := range observed.Resources {
		if r.Type == "volume" && r.Kind == kindLink {
			fmt.Fprintf(out, "remove volume %s\n", r.Name)
			if err := c.API.VolumeRemove(ctx, r.Name, true); err != nil {
				return fmt.Errorf("remove volume %s: %w", r.Name, err)
			}
		}
	}
	return nil
}
