// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/stack"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// --- system check ---------------------------------------------------------------------------------

func newSystemCommand() *cobra.Command {
	cmd := group(&cobra.Command{Use: "system", Short: "What egzo depends on, outside any project"})
	cmd.AddCommand(&cobra.Command{
		Use:   "check",
		Short: "Check the engine, its isolation and git",
		Long: "Check what egzo depends on, with no project file: that the engine answers, whether it runs rootless,\n" +
			"which OCI runtime containers run under (the engine's default), that internal networks work, that the engine's default log driver can be read back and\n" +
			"followed (egzo uses the engine's own logging and reads it), and git (in the egzo image, which makes the worktrees,\n" +
			"and on this host, where the worktrees are read; both need 2.48 or later for relative worktree links), and that the control sidecar\n" +
			"of every project on the engine is of this egzo's release (one that is older is named, with what it lacks and where to run up).\n" +
			"Each line starts with ok, warn or fail; egzo exits non-zero when any check fails.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			out := cmd.OutOrStdout()
			failed := false
			report := func(level, format string, a ...any) {
				if level == "fail" {
					failed = true
				}
				fmt.Fprintf(out, "%-4s %s\n", level, fmt.Sprintf(format, a...))
			}

			c, err := engine.Connect(ctx)
			if err != nil {
				report("fail", "engine: %s", firstLine(err.Error()))
			} else {
				defer func() { _ = c.Close() }() // done with it: a failed close changes nothing
				checkEngine(ctx, c, report)
				checkLogs(ctx, c, report)
				checkImageGit(ctx, c, report)
				checkControls(ctx, c, report)
			}
			if failed {
				return ExitError{Code: 1}
			}
			return nil
		},
	})
	return cmd
}

// minimumGit is the oldest git that writes relative worktree links (`git worktree add --relative-paths`).
var minimumGit = [2]int{2, 48}

var gitVersion = regexp.MustCompile(`git version (\d+)\.(\d+)`)

// gitAtLeast parses `git --version` output and says whether it is the minimum or later.
func gitAtLeast(output string) (version string, ok bool) {
	match := gitVersion.FindStringSubmatch(output)
	if match == nil {
		return "", false
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	version = match[1] + "." + match[2]
	return version, major > minimumGit[0] || (major == minimumGit[0] && minor >= minimumGit[1])
}

// checkImageGit asks the egzo image, which runs every git job, for its git. It does not pull the image.
func checkImageGit(ctx context.Context, c *engine.Client, report func(level, format string, a ...any)) {
	image := imageRef()
	if _, err := c.API.ImageInspect(ctx, image); err != nil {
		report("warn", "git in the egzo image: not checked, %s is not available locally (egzo project up pulls it)", image)
		return
	}
	output, err := stack.RunPrep(ctx, c, stack.PrepSpec{
		Image: image, Cmd: []string{"git", "--version"},
		Identity: engine.Identity{Project: "egzo-system-check", Service: "prep", Kind: "prep"},
		Timeout:  time.Minute,
	})
	if err != nil {
		report("fail", "git in the egzo image: cannot run: %s", firstLine(err.Error()))
		return
	}
	if version, ok := gitAtLeast(output); ok {
		report("ok", "git in the egzo image: %s", version)
	} else {
		report("fail", "git in the egzo image: %q is older than %d.%d: worktrees cannot be made with relative links", strings.TrimSpace(output), minimumGit[0], minimumGit[1])
	}
}

// checkControls asks the control sidecar of every running project on the engine how it stands against this egzo: until `up` runs, a
// project keeps the sidecars of the egzo that brought it up last.
func checkControls(ctx context.Context, c *engine.Client, report func(level, format string, a ...any)) {
	list, err := c.API.ContainerList(ctx, container.ListOptions{Filters: filters.NewArgs(
		filters.Arg("label", engine.LabelKind+"=control"), filters.Arg("status", "running"))})
	if err != nil {
		report("warn", "control sidecars: cannot list them: %s", firstLine(err.Error()))
		return
	}
	current := 0
	for _, item := range list {
		project, dir := item.Labels[engine.LabelProject], item.Labels[engine.LabelProjectDir]
		if project == "" {
			continue
		}
		asking, cancel := context.WithTimeout(ctx, 10*time.Second) // one sidecar that does not answer holds up no other
		about, err := stack.ControlAbout(asking, c, project)
		cancel()
		if err != nil && !errors.Is(err, stack.ErrNoAbout) {
			report("warn", "project %s (%s): the control sidecar could not be asked what it is: %s", termsafe.Line(project), termsafe.Line(dir), firstLine(err.Error()))
			continue
		}
		lag := stack.ControlLag(about, err)
		if lag == "" {
			current++
			continue
		}
		report("warn", "project %s (%s): the control sidecar is %s", termsafe.Line(project), termsafe.Line(dir), lag)
	}
	if current > 0 {
		report("ok", "control sidecars: %d project(s) on this egzo's release", current)
	}
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func checkEngine(ctx context.Context, c *engine.Client, report func(level, format string, a ...any)) {
	name := "Docker"
	if c.IsPodman() {
		name = "Podman"
	}
	version, err := c.API.ServerVersion(ctx)
	if err != nil {
		report("fail", "engine: %v", err)
		return
	}
	report("ok", "engine: %s %s answers at %s", name, version.Version, c.Host)

	info, err := c.API.Info(ctx)
	if err != nil {
		report("warn", "engine: cannot read its configuration: %v", err)
		return
	}
	runtimes := engine.RuntimesOf(info)
	rootless := false
	for _, option := range info.SecurityOptions {
		rootless = rootless || strings.Contains(option, "rootless")
	}
	if rootless {
		report("ok", "engine runs rootless: a compromised container is only you")
	} else {
		report("ok", "%s", rootfulLine(info.DefaultRuntime))
	}
	checkInternalNetworks(ctx, c, report)
	// egzo's own containers run under the engine's default runtime, which is the sysadmin's choice, and agents too unless their
	// template names one. Shown so that anyone can confirm what they run on; never a warning, most engines run runc.
	report("ok", "runtime: containers run under %s, the engine's default OCI runtime, and agents under it unless their template names another", info.DefaultRuntime)
	if len(runtimes) > 0 {
		report("ok", "runtimes: %s", runtimeList(runtimes))
	}
}

// runtimeList names the engine's runtimes, which a template can name, each with its kind as the engine tells it.
func runtimeList(runtimes []engine.Runtime) string {
	described := make([]string, len(runtimes))
	for i, r := range runtimes {
		kind := r.Kind
		if kind == "" {
			kind = "kind not reported by the engine"
		}
		if r.Default {
			kind += ", the default"
		}
		described[i] = fmt.Sprintf("%s (%s)", r.Name, kind)
	}
	return strings.Join(described, ", ")
}

// sandboxedRuntimes are the OCI runtimes that isolate a container from the host beyond what a plain container has:
// gVisor's runsc answers its system calls in user space, and sysbox's sysbox-runc puts every container in a Linux user
// namespace (docs/gvisor.md, docs/sysbox.md). Known by name: the engine may not report what runs a runtime.
var sandboxedRuntimes = map[string]string{
	"runsc":       "gVisor",
	"sysbox-runc": "sysbox",
}

// rootfulLine is what `system check` says about a rootful engine. A host whose default runtime already sandboxes its
// containers is told what runs; one that runs them on the host kernel is pointed at both, so that the advice is never
// what the host already does.
func rootfulLine(defaultRuntime string) string {
	if sandboxed, ok := sandboxedRuntimes[defaultRuntime]; ok {
		return fmt.Sprintf("engine runs rootful: agents run as your user without capabilities, and containers run under %s, a sandboxed runtime (%s)", defaultRuntime, sandboxed)
	}
	return "engine runs rootful: agents run as your user without capabilities, but a container escape is root; consider rootless, or a sandboxed runtime such as gVisor (runsc) or sysbox (sysbox-runc) as the engine's default"
}

// --- ca rotate ------------------------------------------------------------------------------------

func newRotateCACommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "rotate-ca",
		Short: "Issue a new project CA and restart the agents so they trust it",
		Long: "The proxy holds the project's CA key and intercepts only the hosts that get a credential injected.\n" +
			"rotate makes a new CA, publishes its certificate to the agents, and restarts them, because most\n" +
			"programs read their trust store only when they start. The new CA's key is sealed with the secret key\n" +
			"the file names now: after the secret key changed, it is how the project moves to the new one.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			proxy, err := s.service("proxy")
			if err != nil {
				return err
			}
			if proxy.State != "running" {
				return fmt.Errorf("the proxy is %s: run `egzo project up` first", proxy.State)
			}
			// The new CA is sealed with the file's secret key: a rotation is also how a project moves to another key.
			key, err := stack.ReadSecretKey(s.Resolved.Secrets[s.Resolved.SecretKey], s.Dir)
			if err != nil {
				return fmt.Errorf("secret %s (the secret key): %w", s.Resolved.SecretKey, err)
			}
			body, err := json.Marshal(map[string]string{"project": s.Resolved.Name, "secret_key": key})
			if err != nil {
				return err
			}
			result, err := s.engine.Exec(ctx, proxy.ID, []string{"/egzo", "proxy", "request", "POST", "/ca/rotate"}, bytes.NewReader(body))
			if err != nil {
				return err
			}
			if result.ExitCode != 0 {
				return fmt.Errorf("rotate the CA: %s", strings.TrimSpace(string(result.Stderr)))
			}
			var rotated struct{ CA string }
			if err := json.Unmarshal(result.Stdout, &rotated); err != nil {
				return fmt.Errorf("rotate the CA: the proxy's answer is not understood: %w", err)
			}
			if len(rotated.CA) >= 12 {
				fmt.Fprintf(cmd.OutOrStdout(), "new CA %s\n", rotated.CA[:12])
			}
			if s.Resolved.Hub != nil { // after the CA: a link that cannot follow must not hold back a key that has to change
				if err := stack.RekeyLink(ctx, s.engine, s.Resolved.Name, key); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: the link's key stays sealed with the old secret key: %v\n", err)
				}
			}
			timeout := 5
			for _, r := range s.observed.Resources {
				if r.Type == "container" && r.Kind == "agent" && r.State == "running" {
					fmt.Fprintf(cmd.OutOrStdout(), "restart %s\n", r.Instance)
					if err := s.engine.API.ContainerRestart(ctx, r.ID, container.StopOptions{Timeout: &timeout}); err != nil {
						return fmt.Errorf("restart %s: %w", r.Instance, err)
					}
				}
			}
			return nil
		},
	}
}

// --- proxy rules and the audit filter ---------------------------------------------------------------

func newProxyRulesCommand(opts *options) *cobra.Command {
	var only string
	cmd := &cobra.Command{
		Use:   "rules",
		Short: "Show what each agent may reach, and which credentials are injected where",
		Long: "Show the egress policy as egzo.yaml defines it, per agent: the hosts it may reach and the services\n" +
			"that get a credential injected. Secrets are shown by name, never by value.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadProject(opts)
			if err != nil {
				return err
			}
			// The rules belong to templates; an instance has those of its template.
			templates := map[string]string{} // the name shown -> the template it is read from
			for _, name := range agentNames(p.Resolved.Agents) {
				templates[name] = name
			}
			if only != "" {
				if _, ok := p.Resolved.Agents[only]; ok {
					templates = map[string]string{only: only}
				} else if template, ok := instanceTemplate(cmd.Context(), p.Resolved.Name, only); ok && p.Resolved.Agents[template].Harness != "" {
					templates = map[string]string{only: template}
				} else {
					return fmt.Errorf("no template or instance %q (templates: %s)", only, strings.Join(agentNames(p.Resolved.Agents), ", "))
				}
			}
			table := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(table, "AGENT\tPROFILE\tHOST\tACCESS")
			for _, name := range sortedNames(templates) {
				profileName := p.Resolved.Agents[templates[name]].Egress
				profile := p.Resolved.Egress[profileName]
				for _, host := range profile.Allow {
					fmt.Fprintf(table, "%s\t%s\t%s\tallowed\n", name, profileName, host)
				}
				services := make([]string, 0, len(profile.Services))
				for service := range profile.Services {
					services = append(services, service)
				}
				sort.Strings(services)
				for _, service := range services {
					definition := profile.Services[service]
					access := "allowed"
					if definition.Inject != nil {
						access = fmt.Sprintf("credential injected as %s (service %s, secret %s)", definition.Inject.Header, service, definition.SecretRef())
					}
					if definition.Placeholder != "" {
						places := append(append([]string{}, definition.Fields...), definition.Headers...)
						access = fmt.Sprintf("placeholder $%s swapped for the secret in %s only (service %s, secret %s)", definition.Placeholder,
							strings.Join(places, ", "), service, definition.SecretRef())
					}
					for _, host := range definition.Hosts {
						fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", name, profileName, host, access)
					}
				}
			}
			return table.Flush()
		},
	}
	cmd.Flags().StringVar(&only, "agent", "", "only this template, or the template of this instance")
	return cmd
}

// instanceTemplate finds the template an instance was spawned from, when the engine can say.
func instanceTemplate(ctx context.Context, project, name string) (string, bool) {
	c, err := engine.Connect(ctx)
	if err != nil {
		return "", false
	}
	defer func() { _ = c.Close() }() // done with it: a failed close changes nothing
	observed, err := stack.Observe(ctx, c, project)
	if err != nil {
		return "", false
	}
	instance, ok := observed.Instance(name)
	return instance.Template, ok
}

func sortedNames(m map[string]string) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// agentLines passes on the audit lines of one agent.
type agentLines struct {
	out    io.Writer
	agent  string
	buffer []byte
}

func (w *agentLines) Write(p []byte) (int, error) {
	w.buffer = append(w.buffer, p...)
	for {
		end := bytes.IndexByte(w.buffer, '\n')
		if end < 0 {
			break
		}
		line := w.buffer[:end]
		var event struct{ Agent string }
		if json.Unmarshal(line, &event) == nil && event.Agent == w.agent {
			if _, err := w.out.Write(append(append([]byte{}, line...), '\n')); err != nil {
				return 0, err
			}
		}
		w.buffer = w.buffer[end+1:]
	}
	return len(p), nil
}

// checkInternalNetworks makes sure the engine can make an internal network, the one thing the isolation
// of every agent stands on: no route out except through the proxy.
func checkInternalNetworks(ctx context.Context, c *engine.Client, report func(level, format string, a ...any)) {
	name := fmt.Sprintf("egzo-doctor-%d", os.Getpid())
	created, err := c.API.NetworkCreate(ctx, name, engine.NetworkOptions(true, nil))
	if err != nil {
		report("fail", "network: the engine cannot create an internal network, which agents' isolation needs: %s", firstLine(err.Error()))
		return
	}
	defer func() { _ = c.API.NetworkRemove(context.WithoutCancel(ctx), created.ID) }() // best effort cleanup
	inspected, err := c.API.NetworkInspect(ctx, created.ID, network.InspectOptions{})
	if err != nil || !inspected.Internal {
		report("fail", "network: the engine made a network that is not internal: agents would have a route out")
		return
	}
	// On Docker the host is the gateway of a bridge unless the bridge has no address (engine.GatewayModeIPv4); an engine older than
	// Docker 28 ignores the option. Podman ignores it too, and needs it not: see engine.GatewayModeIPv4.
	if !c.IsPodman() {
		for _, config := range inspected.IPAM.Config {
			if config.Gateway != "" {
				report("warn", "network: internal networks work, but the host has an address (%s) on them, so agents can reach what "+
					"listens on the host: Docker 28 or later is needed", config.Gateway)
				return
			}
		}
	}
	report("ok", "network: internal networks work (no route out except the proxy, and the host is not on them)")
}
