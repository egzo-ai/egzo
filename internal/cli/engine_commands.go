// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/stack"
	"github.com/egzo-ai/egzo/internal/version"
)

// EnvImage overrides the all-in-one egzo image that runs the sidecars.
const EnvImage = "EGZO_IMAGE"

// EnvHarnessPrefix overrides where harness images come from: the image of a harness is
// <prefix><harness>:<version>, by default ghcr.io/egzo-ai/egzo-harness-<harness>:<version>.
const EnvHarnessPrefix = "EGZO_HARNESS_PREFIX"

func imageRef() string {
	if image := os.Getenv(EnvImage); image != "" {
		return image
	}
	return "ghcr.io/egzo-ai/egzo:" + version.Version
}

// session is a loaded project connected to its engine, with its resources observed. Every
// command that touches the engine starts here, so the same-name-other-directory refusal applies
// to all of them.
type session struct {
	*project
	engine   *engine.Client
	observed stack.Observed
}

func (s *session) close() { _ = s.engine.Close() } // best effort: a failed close changes nothing

// prepEnv is what the prep containers of this session need: the egzo image and the user who owns the volumes. A
// published project says both (they are what `up` used, whoever runs this command); otherwise this process's own.
func (s *session) prepEnv(ctx context.Context) stack.PrepEnv {
	if published, err := stack.ReadPublished(ctx, s.engine, s.Resolved.Name); err == nil && published.Image != "" {
		return stack.PrepEnv{Image: published.Image, User: published.User}
	}
	return stack.PrepEnv{Image: imageRef(), User: stack.AgentUser(s.engine)}
}

// ownPrepEnv is prepEnv with this egzo's own image: the one `up` ran with can be older, and lack what a helper is asked to do.
func (s *session) ownPrepEnv(ctx context.Context) stack.PrepEnv {
	env := s.prepEnv(ctx)
	env.Image = imageRef()
	return env
}

func openSession(ctx context.Context, opts *options) (*session, error) {
	p, err := loadProject(opts)
	if err != nil {
		return nil, err
	}
	if !opts.quiet {
		printWarnings(p.Warnings)
	}
	c, err := engine.Connect(ctx)
	if err != nil {
		return nil, err
	}
	observed, err := stack.Observe(ctx, c, p.Resolved.Name)
	if err != nil {
		_ = c.Close() // best effort: a failed close changes nothing
		return nil, err
	}
	if err := stack.CheckOwnership(observed, p.Resolved.Name, p.Dir); err != nil {
		_ = c.Close() // best effort: a failed close changes nothing
		return nil, err
	}
	return &session{project: p, engine: c, observed: observed}, nil
}

// quitGrace is how long a command has to unwind, release its project lock and return after SIGQUIT before it is
// ended anyway.
var quitGrace = 10 * time.Second

// stoppedBySIGQUIT says a SIGQUIT asked the running command to stop. main exits with status 2 when it did, whatever
// the command returned, once the command and its deferred functions have run.
var stoppedBySIGQUIT atomic.Bool

// StoppedBySIGQUIT reports whether a SIGQUIT asked the running command to stop.
func StoppedBySIGQUIT() bool { return stoppedBySIGQUIT.Load() }

func commandContext(cmd *cobra.Command) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(cmd.Context())
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
	done := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	finished := false
	var force *time.Timer
	stop := func() {
		once.Do(func() {
			signal.Stop(signals)
			mu.Lock()
			finished = true
			if force != nil {
				force.Stop()
			}
			close(done)
			mu.Unlock()
			cancel()
		})
	}
	go func() {
		select {
		case <-done:
			return
		case sig := <-signals:
			mu.Lock()
			doneAlready := finished
			mu.Unlock()
			if doneAlready {
				return
			}
			if sig == syscall.SIGQUIT {
				// Like the Go runtime, say where every goroutine is waiting, then let the command unwind and
				// release what it holds. A command that cannot ends after quitGrace instead of waiting forever.
				dumpGoroutines(os.Stderr)
				stoppedBySIGQUIT.Store(true)
				mu.Lock()
				if !finished {
					force = time.AfterFunc(quitGrace, func() { os.Exit(2) })
				}
				mu.Unlock()
			}
			// The first signal asks the command to stop; once it has, the default behaviour comes back, so a
			// second one ends a command that is slow to wind down.
			signal.Stop(signals)
			cancel()
		}
	}()
	return ctx, stop
}

// dumpGoroutines writes every goroutine's stack to w, as the Go runtime does on SIGQUIT before exiting. SIGQUIT is
// caught so the command can release its project lock; the stacks are written first, while it is still blocked.
func dumpGoroutines(w io.Writer) {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			_, _ = w.Write(buf[:n])
			return
		}
		buf = make([]byte, 2*len(buf))
	}
}

func newUpCommand(opts *options) *cobra.Command {
	var dryRun, recreate, noRecreate, removeOrphans, force bool
	cmd := &cobra.Command{
		Use:   "up",
		Short: "Bring up the project's infrastructure and publish its templates",
		Long: "Bring up the project's infrastructure (the control sidecar, the egress proxy, their networks and volumes),\n" +
			"load the egress policy and publish the agent templates in egzo.yaml. up starts no agent: spawn one\n" +
			"with `egzo agent spawn TEMPLATE`. up always returns once converged; there is no foreground mode.\n" +
			"\n" +
			"An instance whose template changed is recreated, as `egzo agent recreate` does: a new container on the data it has. A\n" +
			"stopped one stays stopped. up refuses, and changes nothing, when one of them runs or would not see all its files any more:\n" +
			"--force recreates them all the same, and --no-recreate leaves them as they are, marked stale.\n" +
			"An instance whose template is gone stays, with a warning; --remove-orphans removes its container and keeps its data, and\n" +
			"needs --force while it runs.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			if !dryRun {
				release, err := stack.Lock(ctx, s.engine, s.Resolved.Name, imageRef())
				if err != nil {
					return err
				}
				defer releaseLock(cmd, release)
			}

			options := stack.Options{DryRun: dryRun, Recreate: recreate, NoRecreate: noRecreate, RemoveOrphans: removeOrphans, Force: force, Image: imageRef(), HarnessPrefix: os.Getenv(EnvHarnessPrefix), Warnings: cmd.ErrOrStderr()}
			if !dryRun {
				return stack.Up(ctx, s.engine, s.Resolved, s.Dir, options, cmd.OutOrStdout())
			}
			changes, err := dryRunUp(ctx, s, options, cmd.OutOrStdout())
			if err != nil {
				return err
			}
			if changes > 0 {
				return ExitError{Code: 1}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would change without changing anything")
	cmd.Flags().BoolVar(&recreate, "recreate", false, "recreate the sidecars even when their configuration is unchanged")
	cmd.Flags().BoolVar(&noRecreate, "no-recreate", false, "leave the instances whose template changed as they are")
	cmd.Flags().BoolVar(&removeOrphans, "remove-orphans", false, "remove the containers of instances whose template is gone; their data stays")
	cmd.Flags().BoolVar(&force, "force", false, "recreate or remove running instances too, and recreate those that would not see all their files any more")
	return cmd
}

// dryRunUp prints what `up` would do and counts the changes: what a dry run says about checking, not about
// changing, is not one.
func dryRunUp(ctx context.Context, s *session, options stack.Options, out io.Writer) (int, error) {
	var buffer bytes.Buffer
	if err := stack.Up(ctx, s.engine, s.Resolved, s.Dir, options, &buffer); err != nil {
		return 0, err
	}
	changes := 0
	scanner := bufio.NewScanner(&buffer)
	for scanner.Scan() {
		line := scanner.Text()
		fmt.Fprintln(out, line)
		if line != "nothing to do" && !strings.HasPrefix(line, "would check") {
			changes++
		}
	}
	return changes, nil
}

func newDownCommand(opts *options) *cobra.Command {
	var force bool
	var options stack.DownOptions
	cmd := &cobra.Command{
		Use:   "down",
		Short: "Remove the project's containers and networks",
		Long: "Remove the project's containers (the sidecars and the agents), its networks and egzo's own state: the messages, the CA\n" +
			"and the sign-ins. It is refused while an agent runs, and removes nothing then; --force removes running agents too.\n" +
			"The data stays: the workspaces, the base clones, and what each agent has, its home, disk image, worktrees and branches.\n" +
			"After the next `egzo project up`, `egzo agent spawn TEMPLATE NAME --reuse` continues with that of an agent.\n" +
			"--volumes deletes all of it. Existing engine volumes and directories of the host are never touched.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			release, err := stack.Lock(ctx, s.engine, s.Resolved.Name, imageRef())
			if err != nil {
				return err
			}
			defer releaseLock(cmd, release)
			// what an instance made while this command waited for the lock must be removed too
			if s.observed, err = stack.Observe(ctx, s.engine, s.Resolved.Name); err != nil {
				return err
			}
			var running []string
			for _, instance := range s.observed.Instances() {
				if instance.State == "running" {
					running = append(running, instance.Name)
				}
			}
			if len(running) > 0 && !force {
				return fmt.Errorf("agents are running: %s; stop them (egzo stop NAME) or use --force to remove them",
					strings.Join(running, ", "))
			}
			return stack.Down(ctx, s.engine, s.observed, s.ownPrepEnv(ctx), s.Resolved.Name, s.Dir, options, cmd.OutOrStdout())
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "remove running agents too")
	cmd.Flags().BoolVarP(&options.Volumes, "volumes", "v", false, "delete the data too: the workspaces, and the agents' homes, disk images, worktrees and branches")
	return cmd
}

func newPsCommand(opts *options) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "ps",
		Short: "List the project's containers: the sidecars and the instances",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			// Stale is judged against what `up` would publish from the file, which is what it recreates.
			var published *stack.Published
			if p, err := currentTemplates(s); err == nil {
				published = &p
			} else {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: cannot tell which instances are stale: %v\n", err)
			}
			reported := reportedStatuses(ctx, s)
			reportLink(ctx, s, reported)
			reportControl(ctx, s, reported)
			for instance, release := range stack.ImageReleases(ctx, s.engine, s.observed) {
				report := reported[instance]
				report.ImageRelease = release
				reported[instance] = report
			}
			rows := stack.Rows(s.observed, reported, published)
			if asJSON {
				if rows == nil {
					rows = []stack.Row{}
				}
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(rows)
			}
			stack.WriteStatus(rows, time.Now(), cmd.OutOrStdout())
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the containers as a JSON array")
	return cmd
}

// reportedStatuses asks the control sidecar what each agent last said about itself. It is best
// effort: ps still works when the sidecar is not running.
func reportedStatuses(ctx context.Context, s *session) map[string]stack.Report {
	reported := map[string]stack.Report{}
	reply, err := stack.ControlRequest(ctx, s.engine, s.Resolved.Name, "GET", "/v1/agents", nil)
	if err != nil {
		return reported
	}
	var statuses []struct {
		ID, Name, Status, Activity string
		Open                       int
		Waiting                    bool
		Exposed                    []stack.Exposure
	}
	if json.Unmarshal(reply, &statuses) == nil {
		// The sidecar speaks of instances by id; ps rows are keyed by the name the instance has now.
		byID := map[string]string{}
		for _, instance := range s.observed.Instances() {
			byID[instance.ID] = instance.Name
		}
		for _, status := range statuses {
			name := byID[status.ID]
			if name == "" {
				name = status.Name
			}
			if name == "" {
				name = status.ID
			}
			reported[name] = stack.Report{Status: status.Status, Activity: status.Activity, Open: status.Open, Waiting: status.Waiting, Exposed: status.Exposed}
		}
	}
	return reported
}

// reportControl adds how the control sidecar stands against this egzo: an older one is named, with what it lacks and the fix. Best effort.
func reportControl(ctx context.Context, s *session, reported map[string]stack.Report) {
	if lag := stack.ControlLag(stack.ControlAbout(ctx, s.engine, s.Resolved.Name)); lag != "" {
		reported[stack.ControlReport] = stack.Report{Status: lag}
	}
}

// reportLink adds where the link stands to what ps reports. Best effort, like the sidecar's statuses.
func reportLink(ctx context.Context, s *session, reported map[string]stack.Report) {
	if s.Resolved.Hub == nil {
		return
	}
	if status, err := stack.LinkStatus(ctx, s.engine, s.Resolved.Name, 0); err == nil {
		reported[stack.LinkReport] = stack.Report{Status: status.Text()}
	}
}
