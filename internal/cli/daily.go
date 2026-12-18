// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"

	"github.com/docker/docker/api/types/container"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/stack"
)

// ExitError carries the exit code of a command run in a container, so egzo exits with it.
type ExitError struct{ Code int }

func (e ExitError) Error() string { return fmt.Sprintf("command exited with code %d", e.Code) }

// IsExitError reports the exit code when err is an ExitError.
func IsExitError(err error) (int, bool) {
	var exit ExitError
	if errors.As(err, &exit) {
		return exit.Code, true
	}
	return 0, false
}

// service finds the project's container for a name: a sidecar (control, proxy) or an instance.
func (s *session) service(name string) (*stack.Resource, error) {
	var found *stack.Resource
	for i := range s.observed.Resources {
		r := &s.observed.Resources[i]
		if r.Type != "container" {
			continue
		}
		if (r.Kind == "agent" && r.Instance == name) || (r.Kind != "agent" && r.Service == name) {
			found = r
		}
	}
	if found != nil {
		return found, nil
	}
	if _, isTemplate := s.Resolved.Agents[name]; isTemplate {
		return nil, fmt.Errorf("%s is a template; spawn it first: egzo agent spawn %s", name, name)
	}
	known := []string{"control", "proxy"}
	known = append(known, s.observed.InstanceNames()...)
	return nil, fmt.Errorf("no service or instance %q in project %q (%s); is the project up?", name, s.Resolved.Name, strings.Join(known, ", "))
}

func newLogsCommand(opts *options) *cobra.Command {
	var follow bool
	var tail string
	cmd := &cobra.Command{
		Use:   "logs SERVICE",
		Short: "Show a service's logs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			opts.envWarned = true // the output of the command is the command's: no warning of ours in it
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			return streamLogs(ctx, s, args[0], follow, tail, cmd)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "follow the log output")
	cmd.Flags().StringVar(&tail, "tail", "all", "number of lines to show from the end of the logs")
	return cmd
}

func streamLogs(ctx context.Context, s *session, name string, follow bool, tail string, cmd *cobra.Command) error {
	target, err := s.service(name)
	if err != nil {
		return err
	}
	reader, err := s.engine.API.ContainerLogs(ctx, target.ID, container.LogsOptions{
		ShowStdout: true, ShowStderr: true, Follow: follow, Tail: tail,
	})
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }() // read only
	_, err = engine.Demux(cmd.OutOrStdout(), cmd.ErrOrStderr(), reader)
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func newExecCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "exec SERVICE -- COMMAND [ARG...]",
		Short: "Run a command in a service's container",
		Long: "Run a command in a service's container. With a terminal on both ends it gets a terminal of its own,\n" +
			"and window resizes follow. egzo exits with the command's exit code.",
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			opts.envWarned = true // the output of the command is the command's: no warning of ours in it
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			target, err := s.service(args[0])
			if err != nil {
				return err
			}
			return runIn(ctx, s.engine, target.ID, args[1:])
		},
	}
}

// runIn runs a command in a container, with a terminal when stdin and stdout both are terminals.
func runIn(ctx context.Context, c *engine.Client, id string, command []string) error {
	tty := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	stream := engine.Stream{In: os.Stdin, Out: os.Stdout, Err: os.Stderr, TTY: tty}

	var resized chan struct{}
	if tty {
		stream.Size = func() (uint, uint) {
			width, height, err := term.GetSize(int(os.Stdout.Fd()))
			if err != nil {
				return 80, 24
			}
			return uint(width), uint(height)
		}
		state, err := term.MakeRaw(int(os.Stdin.Fd()))
		if err != nil {
			return err
		}
		defer func() { _ = term.Restore(int(os.Stdin.Fd()), state) }() // best effort: nothing else to do with the terminal

		resized = make(chan struct{}, 1)
		winch := make(chan os.Signal, 1)
		signal.Notify(winch, syscall.SIGWINCH)
		defer signal.Stop(winch)
		go func() {
			for range winch {
				select {
				case resized <- struct{}{}:
				default:
				}
			}
		}()
	}

	code, err := c.ExecStream(ctx, id, command, stream, resized)
	if err != nil {
		return err
	}
	if code != 0 {
		return ExitError{Code: code}
	}
	return nil
}

func newLifecycleCommand(opts *options, verb, short string) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " SERVICE",
		Short: short,
		Long:  short + ". This works on the existing container and never reconciles: use `egzo project up` to apply changes.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			target, err := s.service(args[0])
			if err != nil {
				return err
			}
			timeout := 5
			switch verb {
			case "start":
				if err := ensureDirectories(ctx, s, target, cmd.ErrOrStderr()); err != nil {
					return err
				}
				err = s.engine.API.ContainerStart(ctx, target.ID, container.StartOptions{})
			case "stop":
				err = s.engine.API.ContainerStop(ctx, target.ID, container.StopOptions{Timeout: &timeout})
			case "restart":
				if err := ensureDirectories(ctx, s, target, cmd.ErrOrStderr()); err != nil {
					return err
				}
				err = s.engine.API.ContainerRestart(ctx, target.ID, container.StopOptions{Timeout: &timeout})
				if err == nil {
					// A restart returns when the container started, not when it answers: wait for its healthcheck, so the policy
					// below is not pushed at a sidecar that is still coming up (under load that took longer than the retry there).
					err = stack.WaitHealthy(ctx, s.engine, target.ID)
				}
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", verb, args[0])
			if args[0] == "proxy" && verb != "stop" {
				// the proxy keeps its policy in memory: give it back what it lost
				if err := stack.ReloadPolicy(ctx, s.engine, s.Resolved, s.Dir); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: the proxy has no egress policy: %v\nrun `egzo project up` once the problem is fixed\n", err)
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), "load egress policy into proxy")
				}
			}
			return nil
		},
	}
}

func newProxyLogCommand(opts *options) *cobra.Command {
	var follow bool
	var only string
	cmd := &cobra.Command{
		Use:   "log",
		Short: "Show the proxy's audit trail, one JSON event per line",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			if only != "" {
				// The audit trail holds instance ids. A live agent is named by the user or typed as an id; a removed
				// instance still has its history under the id.
				if instance, ok := s.observed.Instance(only); ok {
					only = instance.ID
				}
				cmd.SetOut(&agentLines{out: cmd.OutOrStdout(), agent: only})
			}
			return streamLogs(ctx, s, "proxy", follow, "all", cmd)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "follow the audit trail")
	cmd.Flags().StringVar(&only, "agent", "", "only the connections of this instance")
	return cmd
}

func newAttachCommand(opts *options) *cobra.Command {
	var readOnly bool
	var detachKeys string
	cmd := &cobra.Command{
		Use:   "attach [INSTANCE]",
		Short: "Attach to an instance's harness TUI",
		Long: "Attach to the native TUI of an agent's harness. Nothing is drawn around it: your terminal shows\n" +
			"exactly what the harness draws, and keeps its own scrollback. Detach with Ctrl-] (--detach-keys).\n" +
			"Several people can attach at once; --read-only watches without typing. Without an instance it attaches to\n" +
			"the session of the container it runs in (what egzo itself does inside an agent's container).",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return attachInContainer(detachKeys, readOnly)
			}
			ctx, stop := commandContext(cmd)
			defer stop()
			opts.envWarned = true // the output of the command is the command's: no warning of ours in it
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			// Say what is wrong with the name before saying there is no terminal.
			if _, err := s.service(args[0]); err != nil {
				return err
			}
			if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
				return fmt.Errorf("attach needs a terminal on both stdin and stdout")
			}
			return attachTo(ctx, s, args[0], detachKeys, readOnly)
		},
	}
	cmd.Flags().BoolVar(&readOnly, "read-only", false, "watch the session without typing into it")
	cmd.Flags().StringVar(&detachKeys, "detach-keys", envOr("EGZO_DETACH_KEYS", "ctrl-]"), "the key that detaches (ctrl-<letter>, ctrl-], ctrl-\\, ctrl-^, ctrl-_)")
	return cmd
}

// runningAgent finds an agent that is running. notOne says what it means for name to be something else.
func (s *session) runningAgent(name, notOne string) (*stack.Resource, error) {
	target, err := s.service(name)
	if err != nil {
		return nil, err
	}
	if target.Kind != "agent" {
		return nil, fmt.Errorf("%s is not an agent: %s", name, notOne)
	}
	if target.State != "running" {
		return nil, fmt.Errorf("agent %q is %s: start it with `egzo agent start %s`", name, target.State, name)
	}
	return target, nil
}

// attachTo attaches the terminal to an instance's session.
func attachTo(ctx context.Context, s *session, name, detachKeys string, readOnly bool) error {
	target, err := s.runningAgent(name, "nothing to attach to")
	if err != nil {
		return err
	}
	if err := sessionHolderIn(ctx, s.engine, target.ID, name); err != nil {
		return err
	}
	command := []string{"egzo", "agent", "attach", "--detach-keys", detachKeys} // no instance: the container's own session
	if readOnly {
		command = append(command, "--read-only")
	}
	err = runIn(ctx, s.engine, target.ID, command)
	if code, isExit := IsExitError(err); isExit && (code == 126 || code == 127) {
		return fmt.Errorf("agent %q has no session to attach to: its image does not contain the egzo session holder "+
			"(egzo harness images do; for a custom image run your program with `egzo agent run -- PROGRAM`)", name)
	}
	if err != nil && strings.Contains(err.Error(), "executable file not found") {
		return fmt.Errorf("agent %q has no session to attach to: its image does not contain egzo (the session holder)", name)
	}
	return err
}

// sessionHolderIn says, before a terminal is attached, when the agent's image has no egzo to hold a session. Asked
// without a terminal so that the answer can be read on every runtime: runc fails the exec of a missing program with
// 126 or 127, but sysbox-runc starts it, writes runc's message to the exec's output and exits 1, which an attached
// terminal would only show raw. Kata fails the exec with 128 and its agent's own words ("the file egzo was not found").
func sessionHolderIn(ctx context.Context, c *engine.Client, id, name string) error {
	result, err := c.Exec(ctx, id, []string{"egzo", "version"}, nil)
	missing := result.ExitCode == 126 || result.ExitCode == 127
	for _, said := range []string{string(result.Stdout), string(result.Stderr), fmt.Sprint(err)} {
		missing = missing || strings.Contains(said, "executable file not found") || strings.Contains(said, "no such file or directory") ||
			strings.Contains(said, "the file egzo was not found")
	}
	if missing {
		return fmt.Errorf("agent %q has no session to attach to: its image does not contain the egzo session holder "+
			"(egzo harness images do; for a custom image run your program with `egzo agent run -- PROGRAM`)", name)
	}
	return nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func agentNames(agents map[string]config.ResolvedAgent) []string {
	names := make([]string, 0, len(agents))
	for name := range agents {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ensureDirectories readies what an agent mounts before it starts: the registrations of its disk volumes, and the volumes of the
// directory workspaces that are missing, empty and the agent user's (the engine would make a missing volume as root, unlabelled).
func ensureDirectories(ctx context.Context, s *session, target *stack.Resource, out io.Writer) error {
	if target.Kind != "agent" {
		return nil
	}
	instance, ok := s.observed.Instance(target.Instance)
	if !ok {
		return nil
	}
	// after a restart of the host, the registrations of its disk volumes (runtime disk:) are gone
	if err := stack.RegisterDisks(ctx, s.engine, s.prepEnv(ctx), s.observed, s.Resolved.Name, s.Dir, []string{instance.Name}, out); err != nil {
		return err
	}
	agent, ok := s.Resolved.Agents[instance.Template]
	if !ok {
		return nil
	}
	return stack.EnsureDirectoryVolumes(ctx, s.engine, s.prepEnv(ctx), s.Resolved, s.Dir, stack.DirectoryWorkspacesOf(s.Resolved, agent)...)
}
