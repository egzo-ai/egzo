// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/egzo-ai/egzo/internal/stack"
)

// lockWait is how long spawn and rm wait for another command that is changing the project: spawning
// several instances at once is what they are for, and a clone can take a while.
const lockWait = 10 * time.Minute

// exitExists is the exit code of `egzo agent spawn` when the name is taken (EEXIST).
const exitExists = 17

// currentTemplates is what `up` would publish from the file as it is now. Staleness is judged against
// it: `up` refuses before it publishes, so the last published templates never differ from the instances.
func currentTemplates(s *session) (stack.Published, error) {
	return stack.Publish(s.Resolved, s.Dir, imageRef(), os.Getenv(EnvHarnessPrefix), stack.AgentUser(s.engine))
}

func newSpawnCommand(opts *options) *cobra.Command {
	var message string
	var attach, wait, asJSON, reuse, noFetch, ahp bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "spawn TEMPLATE [NAME]",
		Short: "Start an agent from a template",
		Long: "Start an agent from one of the templates `egzo project up` published (the agents of egzo.yaml). NAME is the\n" +
			"instance's name, `<template>-<n>` when left out. -m sends it a first message, the task. A name that\n" +
			"is taken fails with exit code 17 and changes nothing. Each git workspace the template lists gives the\n" +
			"instance a worktree of its base clone on a branch of its own, egzo/NAME, made from a fresh fetch\n" +
			"(--no-fetch skips it; a fetch that fails only warns). A worktree or a branch that is there already\n" +
			"fails the spawn; --reuse continues with it. In clone mode (git: {layout: clone}) the instance gets a\n" +
			"clone of its own instead, inside its home, which it makes from the remote when it starts; spawn does no\n" +
			"git work for it, and --no-fetch has nothing to skip.\n" +
			"The instance's name is printed to stdout. --attach attaches to it; --wait (with -m) waits for the\n" +
			"message to be resolved, prints the resolution to stdout and exits as `send --wait` does.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch {
			case asJSON && (wait || attach):
				return fmt.Errorf("--json cannot be used with --wait or --attach: they print and take over the terminal themselves")
			case wait && message == "":
				return fmt.Errorf("--wait needs -m: it waits for the first message to be resolved")
			case wait && attach:
				return fmt.Errorf("--wait and --attach cannot be used together")
			case timeout != 0 && !wait:
				return fmt.Errorf("--timeout only applies to --wait")
			case attach && (!term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd()))):
				return fmt.Errorf("attach needs a terminal on both stdin and stdout")
			case message != "" && strings.TrimSpace(message) == "":
				return fmt.Errorf("-m needs a message")
			}
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()

			request := stack.SpawnRequest{Template: args[0], Actor: operatorActor, NoFetch: noFetch, Reuse: reuse, AHP: ahp}
			if len(args) == 2 {
				request.Name = args[1]
			}
			spawned, err := spawnLocked(ctx, s, request, cmd)
			var exists *stack.ExistsError
			if errors.As(err, &exists) {
				fmt.Fprintln(cmd.ErrOrStderr(), "Error:", err)
				return ExitError{Code: exitExists}
			}
			if err != nil {
				return err
			}
			warnIfTemplateMoved(cmd, s, spawned)
			noteSignIns(ctx, cmd, s, spawned)
			// the new instance is a fact now: messages and attach find it
			if observed, err := stack.Observe(ctx, s.engine, s.Resolved.Name); err == nil {
				s.observed = observed
			}

			switch {
			case asJSON && !wait:
				data, _ := json.Marshal(map[string]string{"name": spawned.Name, "id": spawned.ID, "service": spawned.Template, "container": spawned.Container, "actor": spawned.Actor})
				fmt.Fprintln(cmd.OutOrStdout(), string(data))
			case wait:
				fmt.Fprintln(cmd.ErrOrStderr(), spawned.Name)
			default:
				fmt.Fprintln(cmd.OutOrStdout(), spawned.Name)
			}
			if message == "" {
				if attach {
					return attachAfterSpawn(ctx, s, spawned.Name)
				}
				return nil
			}
			queued, err := queueMessage(ctx, s, spawned.Name, "", message, false)
			if err != nil {
				return fmt.Errorf("%s was spawned, but its first message could not be sent: %w", spawned.Name, err)
			}
			if wait {
				fmt.Fprintf(cmd.ErrOrStderr(), "queued %s for %s\n", queued.ID, spawned.Name)
				return waitForResolution(ctx, cmd, s, spawned.Name, queued.ID, queued.Seq, timeout)
			}
			if attach {
				return attachAfterSpawn(ctx, s, spawned.Name)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&message, "message", "m", "", "the first message: the instance's task")
	cmd.Flags().BoolVar(&attach, "attach", false, "attach to the instance once it is up")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for the first message to be resolved and print the answer (needs -m)")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "with --wait, give up after this long (exit code 5); the message stays open")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the instance as one JSON object")
	cmd.Flags().BoolVar(&reuse, "reuse", false, "continue with the worktree or the branch an earlier instance of this name left")
	cmd.Flags().BoolVar(&noFetch, "no-fetch", false, "make the worktrees from the base clones as they are, without fetching first")
	cmd.Flags().BoolVar(&ahp, "ahp", false, "spawn in AHP mode: the harness serves its chat over the Agent Host Protocol, for the hub; kept for the instance's life")
	return cmd
}

// lockOrWait takes the project lock, saying so when it has to wait for another command.
func lockOrWait(ctx context.Context, s *session, cmd *cobra.Command) (func() error, error) {
	release, err := stack.Lock(ctx, s.engine, s.Resolved.Name, imageRef())
	if err == nil {
		return release, nil
	}
	var locked *stack.LockedError
	if !errors.As(err, &locked) {
		return nil, err
	}
	held := locked.Holder
	if age := locked.Age(); age != 0 {
		held = fmt.Sprintf("%s for %s", held, age)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "waiting for another egzo command that is changing this project (held by %s)...\n", held)
	return stack.LockWait(ctx, s.engine, s.Resolved.Name, imageRef(), lockWait)
}

// releaseLock removes the project lock at the end of a command and says so on stderr when that fails.
func releaseLock(cmd *cobra.Command, release func() error) {
	if err := release(); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: the project lock was not released: %v\n", err)
	}
}

// warnIfTemplateMoved says so when egzo.yaml no longer matches the template an instance was made from:
// spawn uses what `up` published, and an instance of an outdated template is stale at once.
func warnIfTemplateMoved(cmd *cobra.Command, s *session, spawned stack.Spawned) {
	current, err := currentTemplates(s)
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: cannot tell whether egzo.yaml still matches the published templates: %v\n", err)
		return
	}
	if template, ok := current.Templates[spawned.Template]; !ok || template.Hash != spawned.TemplateHash {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: egzo.yaml has changed since `egzo project up`: %s was made from the published template, so it is stale already; "+
			"run `egzo agent rm %s`, then `egzo project up`, then spawn it again\n", spawned.Name, spawned.Name)
	}
}

// noteSignIns says so when a sign-in a new instance uses (stack.SignInsOf) has none live: its client shows its
// sign-in screen, and the user signs in there. Other OAuth services of the project are not this instance's.
func noteSignIns(ctx context.Context, cmd *cobra.Command, s *session, spawned stack.Spawned) {
	agent, ok := s.Resolved.Agents[spawned.Template]
	if !ok {
		return
	}
	services := stack.SignInsOf(s.Resolved.Egress[agent.Egress], agent.Harness)
	if len(services) == 0 {
		return
	}
	statuses, err := signInStatuses(ctx, s)
	if err != nil {
		return
	}
	name := spawned.Name
	for _, service := range services {
		if statuses[service].State != "live" {
			fmt.Fprintf(cmd.ErrOrStderr(), "note: the OAuth service %s has no sign-in: attach (`egzo agent attach %s`) and sign in where the client asks; "+
				"the proxy keeps the sign-in for every agent of the project\n", service, name)
		}
	}
}

// spawnLocked spawns under the project lock, which is released before the caller waits or attaches.
func spawnLocked(ctx context.Context, s *session, request stack.SpawnRequest, cmd *cobra.Command) (stack.Spawned, error) {
	release, err := lockOrWait(ctx, s, cmd)
	if err != nil {
		return stack.Spawned{}, err
	}
	defer releaseLock(cmd, release)
	return stack.Spawn(ctx, s.engine, s.Resolved.Name, s.Dir, request, cmd.ErrOrStderr())
}

func attachAfterSpawn(ctx context.Context, s *session, name string) error {
	observed, err := stack.Observe(ctx, s.engine, s.Resolved.Name)
	if err != nil {
		return err
	}
	s.observed = observed
	return attachTo(ctx, s, name, envOr("EGZO_DETACH_KEYS", "ctrl-]"), false)
}

// removeInstances removes the instances named, and with them their worktrees. Nothing is removed unless
// everything may be.
func removeInstances(ctx context.Context, cmd *cobra.Command, s *session, names []string, force, worktrees bool) ([]string, error) {
	release, err := lockOrWait(ctx, s, cmd)
	if err != nil {
		return nil, err
	}
	defer releaseLock(cmd, release)
	observed, err := stack.Observe(ctx, s.engine, s.Resolved.Name)
	if err != nil {
		return nil, err
	}
	return removeObserved(ctx, cmd, s, observed, names, force, worktrees)
}

// removeObserved is removeInstances under the lock, for what was just observed. An instance's worktrees stay
// unless worktrees says to delete them, with no check for work in them: what was committed stays on the branch
// egzo/NAME in the base clone either way.
func removeObserved(ctx context.Context, cmd *cobra.Command, s *session, observed stack.Observed, names []string, force, worktrees bool) ([]string, error) {
	if err := checkRemovable(s, observed, names, force); err != nil {
		return nil, err
	}
	return stack.RemoveInstances(ctx, s.engine, observed, s.prepEnv(ctx), s.Resolved.Name, s.Dir, names, true, worktrees, cmd.ErrOrStderr())
}

// checkRemovable says why `egzo agent rm` refuses these names: one is not an instance, or is running without force.
func checkRemovable(s *session, observed stack.Observed, names []string, force bool) error {
	for _, name := range names {
		instance, ok := observed.Instance(name)
		if !ok {
			if _, isTemplate := s.Resolved.Agents[name]; isTemplate {
				return fmt.Errorf("%s is a template, not an instance: nothing to remove (instances: %s; `egzo agent spawn %s` makes one)", name, strings.Join(observed.InstanceNames(), ", "), name)
			}
			return fmt.Errorf("no instance %q in this project (instances: %s)", name, strings.Join(observed.InstanceNames(), ", "))
		}
		if instance.State == "running" && !force {
			return fmt.Errorf("instance %q is running: stop it first (egzo stop %s) or use --force", name, name)
		}
	}
	return nil
}

func newAgentRmCommand(opts *options) *cobra.Command {
	var force, asJSON, stopped, stale, dryRun, yes, worktrees bool
	var olderThan time.Duration
	cmd := &cobra.Command{
		Use:   "rm [INSTANCE...]",
		Short: "Remove instances",
		Long: "Remove instances: the container, the network, the home volume, and the agent's registration in the\n" +
			"control sidecar and the proxy. What was asked of the agent and is still open is closed as failed. A\n" +
			"running instance needs --force. The worktrees of its git workspaces stay, with what the agent left\n" +
			"uncommitted in them: --worktrees deletes them too, with no check first (what the agent committed stays\n" +
			"on its branch egzo/NAME in the base clone), and `docker volume rm PROJECT_ws.WORKSPACE.wt.NAME` deletes\n" +
			"one later. Directory workspaces are never touched. In clone mode the same goes for its clone\n" +
			"(PROJECT_ws.WORKSPACE.clone.NAME), which holds whatever the agent did not push.\n" +
			"\n" +
			"Instead of names, a filter removes every instance that matches any of them: --stopped (not running),\n" +
			"--stale (their template changed or is gone) and --older-than DURATION (created longer ago). It lists what\n" +
			"it would remove and asks first (--yes does not).\n" +
			"\n" +
			"With names or a filter, --dry-run lists what would be removed and changes nothing.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			filtered := stopped || stale || olderThan != 0
			switch {
			case len(args) > 0 && filtered:
				return fmt.Errorf("give instance names or a filter (--stopped, --stale, --older-than), not both")
			case len(args) == 0 && !filtered:
				return fmt.Errorf("say what to remove: INSTANCE..., or --stopped, --stale or --older-than DURATION")
			case olderThan < 0:
				return fmt.Errorf("--older-than must be a positive duration like 24h")
			case filtered:
				return removeMatching(cmd, opts, stopped, stale, olderThan, dryRun, yes, asJSON, worktrees)
			}
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			var removed []string
			if dryRun {
				if err = checkRemovable(s, s.observed, args, force); err == nil {
					for _, name := range args {
						fmt.Fprintf(cmd.OutOrStdout(), "would remove %s\n", name)
					}
				}
			} else {
				removed, err = removeInstances(ctx, cmd, s, args, force, worktrees)
			}
			if asJSON {
				if removed == nil {
					removed = []string{}
				}
				data, _ := json.Marshal(map[string][]string{"removed": removed})
				fmt.Fprintln(cmd.OutOrStdout(), string(data))
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "remove a running instance")
	cmd.Flags().BoolVar(&worktrees, "worktrees", false, "delete the instances' worktrees too, with what they hold that was not committed")
	cmd.Flags().BoolVar(&stopped, "stopped", false, "instances that are not running")
	cmd.Flags().BoolVar(&stale, "stale", false, "instances whose template changed or is gone")
	cmd.Flags().DurationVar(&olderThan, "older-than", 0, "instances created longer ago than this (a duration like 24h)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "list what would be removed and change nothing")
	cmd.Flags().BoolVar(&yes, "yes", false, "with a filter, do not ask before removing")
	cmd.Flags().BoolVar(&asJSON, "json", false, `print {"removed": [names]}`)
	return cmd
}

// removeFilters are the filters of `egzo agent rm`: an instance matches when it matches any of them.
type removeFilters struct {
	stopped, stale bool
	olderThan      time.Duration
}

// removalCandidate is an instance a filter would remove, and why.
type removalCandidate struct{ Name, Reason string }

// removalCandidates picks the instances that match any filter. current is the templates the file defines,
// which stale is judged against.
func removalCandidates(instances []stack.Instance, filters removeFilters, current stack.Published, now time.Time) []removalCandidate {
	var candidates []removalCandidate
	for _, instance := range instances {
		var reasons []string
		if filters.stopped && instance.State != "running" {
			reasons = append(reasons, "stopped")
		}
		if filters.stale && instance.Stale(current) {
			reasons = append(reasons, "stale")
		}
		if filters.olderThan > 0 && now.Sub(instance.Created) > filters.olderThan {
			reasons = append(reasons, "older than "+filters.olderThan.String())
		}
		if len(reasons) > 0 {
			candidates = append(candidates, removalCandidate{instance.Name, strings.Join(reasons, ", ")})
		}
	}
	return candidates
}

// removeMatching removes the instances that match any filter, after listing them and asking.
func removeMatching(cmd *cobra.Command, opts *options, stopped, stale bool, olderThan time.Duration, dryRun, yes, asJSON, worktrees bool) error {
	ctx, stop := commandContext(cmd)
	defer stop()
	s, err := openSession(ctx, opts)
	if err != nil {
		return err
	}
	defer s.close()
	var current stack.Published
	if stale {
		if current, err = currentTemplates(s); err != nil {
			return err
		}
	}
	candidates := removalCandidates(s.observed.Instances(), removeFilters{stopped: stopped, stale: stale, olderThan: olderThan}, current, time.Now())
	names := make([]string, len(candidates))
	for i, c := range candidates {
		names[i] = c.Name
	}
	if dryRun {
		for _, c := range candidates {
			fmt.Fprintf(cmd.OutOrStdout(), "would remove %s (%s)\n", c.Name, c.Reason)
		}
		if asJSON {
			data, _ := json.Marshal(map[string][]string{"removed": []string{}})
			fmt.Fprintln(cmd.OutOrStdout(), string(data))
		}
		return nil
	}
	if len(candidates) == 0 {
		fmt.Fprintln(cmd.ErrOrStderr(), "nothing to remove")
		if asJSON {
			data, _ := json.Marshal(map[string][]string{"removed": []string{}})
			fmt.Fprintln(cmd.OutOrStdout(), string(data))
		}
		return nil
	}
	if !yes {
		var listing []string
		for _, c := range candidates {
			listing = append(listing, fmt.Sprintf("%s (%s)", c.Name, c.Reason))
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Remove these instances?\n  %s\n[y/N] ", strings.Join(listing, "\n  "))
		answer, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			return fmt.Errorf("aborted: nothing was removed")
		}
	}
	// What was listed and confirmed may have changed meanwhile: under the lock, only what still matches
	// every filter and was confirmed is removed.
	release, err := lockOrWait(ctx, s, cmd)
	if err != nil {
		return err
	}
	defer releaseLock(cmd, release)
	observed, err := stack.Observe(ctx, s.engine, s.Resolved.Name)
	if err != nil {
		return err
	}
	confirmed := map[string]bool{}
	for _, name := range names {
		confirmed[name] = true
	}
	var still []string
	for _, c := range removalCandidates(observed.Instances(), removeFilters{stopped: stopped, stale: stale, olderThan: olderThan}, current, time.Now()) {
		if confirmed[c.Name] {
			still = append(still, c.Name)
		}
	}
	removed, err := removeObserved(ctx, cmd, s, observed, still, true, worktrees)
	if asJSON {
		if removed == nil {
			removed = []string{}
		}
		data, _ := json.Marshal(map[string][]string{"removed": removed})
		fmt.Fprintln(cmd.OutOrStdout(), string(data))
	}
	return err
}
