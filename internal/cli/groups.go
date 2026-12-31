// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/seal"
	"github.com/egzo-ai/egzo/internal/stack"
	"github.com/egzo-ai/egzo/internal/vault"
)

// newProjectCommand is the group of commands about the project as a whole: its file, its infrastructure and its CA.
func newProjectCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "project",
		Short: "Create, bring up, check and take down the project",
	}
	cmd.AddCommand(newUpCommand(opts), newDownCommand(opts), newProjectCheckCommand(opts), newRotateCACommand(opts), newUnlockCommand(opts), newRegisterCommand(opts))
	return group(cmd)
}

func newProjectCheckCommand(opts *options) *cobra.Command {
	var resolved bool
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Check egzo.yaml and the secrets it names",
		Long: "Check the project: that egzo.yaml is valid, and that every secret it refers to can be read (never printing a\n" +
			"value). Each line starts with ok, info, warn or fail; egzo exits non-zero when any check fails: an invalid file,\n" +
			"a secret that is missing, empty or unreadable. What `egzo project up` would change is shown, and is not an\n" +
			"error. --resolved prints the configuration with its defaults filled in and reads no secret.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if resolved {
				p, err := loadProject(opts)
				if err != nil {
					return err
				}
				if missing := p.Resolved.MissingSecretKey(); missing != "" {
					return errors.New(missing)
				}
				printWarnings(checkWarnings(p))
				encoder := yaml.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent(2)
				defer func() { _ = encoder.Close() }() // done with it: a failed close changes nothing
				return encoder.Encode(p.Resolved)
			}
			return checkProject(cmd, opts)
		},
	}
	cmd.Flags().BoolVar(&resolved, "resolved", false, "print the resolved configuration, with defaults filled in, and nothing else")
	return cmd
}

// EnvBackendInfo is what `egzo project check` says of a project that reads a secret from the environment or .env.
const EnvBackendInfo = "using an encrypted password store for secrets is recommended"

// checkWarnings are the warnings every command gives and those only `egzo project check` does.
func checkWarnings(p *project) []string {
	return slices.Concat(p.Warnings, p.Resolved.UnusedVaults(), p.Resolved.UnreachableRemotes(), p.Resolved.HostDirectoryWarnings(p.Dir))
}

func checkProject(cmd *cobra.Command, opts *options) error {
	out := cmd.OutOrStdout()
	failed := false
	report := func(level, format string, a ...any) {
		if level == "fail" {
			failed = true
		}
		fmt.Fprintf(out, "%-4s %s\n", level, fmt.Sprintf(format, a...))
	}
	path, err := projectFile(opts)
	if err != nil {
		return err
	}
	p, err := loadProject(opts)
	if err != nil {
		var problems config.Errors
		if errors.As(err, &problems) {
			for _, problem := range problems {
				report("fail", "%s", problem)
			}
		} else {
			report("fail", "%s: %s", filepath.Base(path), err)
		}
		return ExitError{Code: 1}
	}
	if missing := p.Resolved.MissingSecretKey(); missing != "" {
		report("fail", "%s: %s", filepath.Base(path), missing)
		return ExitError{Code: 1}
	}
	report("ok", "%s is valid (project %s, %d template(s))", filepath.Base(path), p.Resolved.Name, len(p.Resolved.Agents))
	for _, warning := range checkWarnings(p) {
		report("warn", "%s", strings.TrimPrefix(warning, "warning: "))
	}
	check := vault.CheckOptions{Dir: p.Dir, MinKeyBytes: seal.MinKeyBytes}
	for _, ref := range sortedSecretRefs(p) {
		secret := p.Resolved.Secrets[ref]
		check.Vaults = append(check.Vaults, vault.CheckVault{Name: secret.Vault, Backend: secret.Backend, Settings: secret.Settings})
		check.Secrets = append(check.Secrets, vault.CheckSecret{
			Ref: ref, Vault: secret.Vault, Name: secret.Name, Backend: secret.Backend, Settings: secret.Settings,
			SecretKey: ref == p.Resolved.SecretKey,
		})
	}
	for _, result := range vault.Check(check) {
		status := result.Status
		if status.Global {
			return errors.New(status.Reason) // the store cannot be queried: no answer about any secret means anything
		}
		if status.State == vault.StateSet && stack.FromDotenv(p.Resolved.Secrets[result.Ref], p.Dir) {
			report("ok", "secret %s is set (from %s)", result.Ref, stack.DotenvFile)
			continue
		}
		if status.State == vault.StateSet {
			report("ok", "secret %s is set", result.Ref)
			continue
		}
		if status.ShortKey {
			report("fail", "secret %s is %s", result.Ref, status.Reason)
			continue
		}
		state := status.State
		if status.Reason != "" {
			state += " (" + status.Reason + ")"
		}
		report("fail", "secret %s is %s", result.Ref, state)
	}
	for _, secret := range p.Resolved.Secrets {
		if secret.Backend == config.EnvBackend {
			report("info", "%s", EnvBackendInfo)
			break
		}
	}
	reportRuntimes(cmd, p.Resolved, report)
	reportSignIns(cmd, opts, report)
	if p.Resolved.Hub != nil {
		reportLinkState(cmd, opts, report)
	}
	if changes, ok := pendingChanges(cmd, opts); ok && changes > 0 {
		report("warn", "the project is not up to date: %d change(s) pending, see `egzo project up --dry-run`", changes)
	}
	if failed {
		return ExitError{Code: 1}
	}
	return nil
}

// reportRuntimes fails a runtime a template or a job template names on Podman, and warns about one the engine does not have:
// spawning or running under it would fail.
func reportRuntimes(cmd *cobra.Command, project *config.Resolved, report func(level, format string, a ...any)) {
	type subject struct {
		label, failure string
		runtime        *config.Runtime
	}
	var subjects []subject
	for _, name := range slices.Sorted(maps.Keys(project.Agents)) {
		if project.Agents[name].Runtime != nil {
			subjects = append(subjects, subject{fmt.Sprintf("agent %q", name), "spawning it fails", project.Agents[name].Runtime})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(project.Jobs)) {
		if project.Jobs[name].Runtime != nil {
			subjects = append(subjects, subject{fmt.Sprintf("job %q", name), "a job of it would fail to start", project.Jobs[name].Runtime})
		}
	}
	if len(subjects) == 0 {
		return
	}
	ctx, stop := commandContext(cmd)
	defer stop()
	c, err := engine.Connect(ctx)
	if err != nil {
		report("warn", "cannot check the runtimes the templates name: %v", err)
		return
	}
	defer func() { _ = c.Close() }() // done with it: a failed close changes nothing
	if c.IsPodman() {
		for _, s := range subjects {
			report("fail", "%s: runtime %q is refused on Podman: %s", s.label, s.runtime.Name, engine.PodmanIgnoresRuntime)
		}
		return
	}
	runtimes, err := c.Runtimes(ctx)
	if err != nil {
		report("warn", "cannot check the runtimes the templates name: %v", err)
		return
	}
	for _, s := range subjects {
		if !engine.HasRuntime(runtimes, s.runtime.Name) {
			report("warn", "%s: runtime %q is not one of the engine's (%s): %s", s.label, s.runtime.Name, engine.RuntimeNames(runtimes), s.failure)
		}
	}
	reportKataMemory(ctx, c, project, runtimes, report)
}

// reportSignIns says, when the proxy runs, how the sign-in of each OAuth service is: none yet is a warning, an ended
// one (revoked, refused by the provider) a failure.
func reportSignIns(cmd *cobra.Command, opts *options, report func(level, format string, a ...any)) {
	ctx, stop := commandContext(cmd)
	defer stop()
	s, err := openSessionQuietly(ctx, opts)
	if err != nil {
		return
	}
	defer s.close()
	statuses, err := signInStatuses(ctx, s)
	if err != nil {
		return
	}
	for _, service := range slices.Sorted(maps.Keys(statuses)) {
		switch status := statuses[service]; status.State {
		case "live":
			report("ok", "service %s is signed in", service)
		case "ended":
			report("fail", "the sign-in of service %s ended (%s): sign in again from an agent that uses it", service, status.Ended)
		default:
			report("warn", "service %s has no sign-in yet: sign in from an agent that uses it (`egzo agent attach`)", service)
		}
	}
}

// reportLinkState says, when the engine can be reached, how the project's link to its hub stands. A project that is not registered yet
// or waits for a network is a warning: it runs without the hub. One the hub revoked is a failure, because only an operator changes that.
func reportLinkState(cmd *cobra.Command, opts *options, report func(level, format string, a ...any)) {
	ctx, stop := commandContext(cmd)
	defer stop()
	s, err := openSessionQuietly(ctx, opts)
	if err != nil {
		return
	}
	defer s.close()
	status, err := stack.LinkStatus(ctx, s.engine, s.Resolved.Name, 0)
	if err != nil {
		report("warn", "the link is not running: `egzo project up` starts it")
		return
	}
	switch status.State {
	case hublink.StateApproved:
		report("ok", "%s", status.Text())
	case hublink.StateRevoked, hublink.StateIncompatible:
		report("fail", "%s", status.Text())
	default:
		report("warn", "link: %s", status.Text())
	}
}

// pendingChanges counts what `up` would change, when the engine can say. It is shown by `project check` and is never an error.
func pendingChanges(cmd *cobra.Command, opts *options) (int, bool) {
	ctx, stop := commandContext(cmd)
	defer stop()
	s, err := openSessionQuietly(ctx, opts)
	if err != nil {
		return 0, false
	}
	defer s.close()
	var buffer bytes.Buffer
	changes, err := dryRunUp(ctx, s, stack.Options{DryRun: true, Image: imageRef(), HarnessPrefix: os.Getenv(EnvHarnessPrefix)}, &buffer)
	if err != nil {
		return 0, false
	}
	return changes, true
}

// openSessionQuietly is openSession for a best-effort look at the engine: it says nothing when the engine is not there.
func openSessionQuietly(ctx context.Context, opts *options) (*session, error) {
	saved := opts.quiet
	opts.quiet = true // project check already reported the warnings
	defer func() { opts.quiet = saved }()
	return openSession(ctx, opts)
}

func newAgentListCommand(opts *options) *cobra.Command {
	var asJSON, removed bool
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List the instances, without the sidecars",
		Long: "List the instances, without the sidecars.\n\n" +
			"With --removed, list instead the instances that are gone and left data in the project, a line per item: the home,\n" +
			"its disk image, the worktrees and the branches egzo/NAME. UNPUSHED counts the commits of a branch that are on no\n" +
			"branch of the remote, as far as the project's base clone knows.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			if removed {
				return listRemoved(ctx, s, asJSON, cmd.OutOrStdout())
			}
			var published *stack.Published
			if p, err := currentTemplates(s); err == nil {
				published = &p
			}
			var rows []stack.Row
			for _, row := range stack.Rows(s.observed, reportedStatuses(ctx, s), published) {
				if row.Kind == "agent" {
					rows = append(rows, row)
				}
			}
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
	cmd.Flags().BoolVar(&removed, "removed", false, "list the instances that are gone and left data")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the instances as a JSON array")
	return cmd
}

func newUnlockCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "unlock",
		Short: "Remove the project's lock, left by a command that was killed",
		Long: "One command at a time changes a project, and the lock is a lease in the engine that the command removes when\n" +
			"it ends. A command that was killed leaves it: a later command takes it over at once when the killed command ran\n" +
			"on this boot in the same pid namespace, and otherwise it expires after 30 minutes. This removes it now and says who\n" +
			"held it. Do not use it while another egzo command is changing the project.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			holder, wasLocked, err := stack.Unlock(ctx, s.engine, s.Resolved.Name)
			if err != nil {
				return err
			}
			if !wasLocked {
				fmt.Fprintln(cmd.OutOrStdout(), "the project is not locked")
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "removed the lock held by %s\n", holder)
			return nil
		},
	}
}
