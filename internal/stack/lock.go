// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/version"
)

// The project lock: one command at a time changes a project. Two `up` runs at once would both create the same
// containers, and a `down` would remove what an `up` is making.
//
// It is a lease held in the engine, so any client of the engine can take it, whatever machine it runs on: a
// container named <project>.lock, created and never started. Creating a container under a name is atomic, so one
// command wins. Labels say who holds it, until when, and on Linux the holder's boot id, pid-namespace inode, pid
// and process start time. The holder removes the container when it is done; a command that was killed leaves the
// lease. A holder is gone at once only when its boot id and pid namespace match the checker's and its pid is absent
// or has another start time; a holder elsewhere (another machine, another pid namespace, or a platform without
// these labels) or one whose labels are missing keeps the lease until it expires or `egzo project unlock` removes
// it. A zombie holder still has its pid, so it keeps the lease until it expires too.
//
// The dot in the name cannot appear in a project, template or instance name, so no resource of the project has it.

// LeaseTTL is how long a lease stays valid without proof that its holder is gone. A command does not renew it:
// it is far longer than any command takes, and a killed holder on the same boot and pid namespace is noticed at once.
const LeaseTTL = 30 * time.Minute

// leaseCreateTimeout bounds creating a lease container after the caller's context ends: the engine may already have made the
// lease, so the create is not cut off mid-flight, and a lease that comes back after the caller stopped is removed by its id.
const leaseCreateTimeout = 2 * time.Minute

// LockName is the name of the lease container of a project.
func LockName(project string) string { return project + ".lock" }

// Holder is who takes the lease, as it is written on it. The hub says which user.
var Holder = func() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("egzo %s, pid %d on %s", version.Version, os.Getpid(), host)
}

// LockedError is what a command that cannot take the lock says.
type LockedError struct {
	Project string
	Holder  string
	Since   time.Time
	Expires time.Time
}

// Age is how long the lease has been held, rounded to the second: zero when Since is unknown or under a second.
func (e *LockedError) Age() time.Duration {
	if e.Since.IsZero() {
		return 0
	}
	age := time.Since(e.Since)
	if age < time.Second {
		return 0
	}
	return age.Round(time.Second)
}

func (e *LockedError) Error() string {
	held := ""
	if age := e.Age(); age != 0 {
		held = fmt.Sprintf(", held for %s", age)
	}
	return fmt.Sprintf("another egzo command is changing this project right now (held by %s%s, until %s): wait for it to finish; "+
		"if that command was killed, `egzo project unlock` removes its lock", e.Holder, held, e.Expires.Local().Format("15:04:05"))
}

// Lock takes the project's lock, or fails with a *LockedError when another command holds it. image is any image the
// engine has or can pull: the egzo image.
func Lock(ctx context.Context, c *engine.Client, project, image string) (release func() error, err error) {
	return lock(ctx, c, project, image, 0, nil)
}

// LockWait is Lock for commands that are meant to run side by side, such as several spawns at once: when another
// command holds the lock it waits for it, up to the timeout, and then fails like Lock.
func LockWait(ctx context.Context, c *engine.Client, project, image string, timeout time.Duration) (release func() error, err error) {
	return lock(ctx, c, project, image, timeout, nil)
}

// LockWaitWithProgress is LockWait, reporting each step as it runs: "pull image REF" when the image is missing, "take the
// project's lock", and while another command holds it, "wait for the project's lock (held by WHO)".
func LockWaitWithProgress(ctx context.Context, c *engine.Client, project, image string, timeout time.Duration, progress func(string)) (release func() error, err error) {
	return lock(ctx, c, project, image, timeout, progress)
}

func lock(ctx context.Context, c *engine.Client, project, image string, wait time.Duration, progress func(string)) (func() error, error) {
	report := func(step string) {
		if progress != nil {
			progress(step)
		}
	}
	if err := ensureImageReporting(ctx, c, image, func() { report("pull image " + image) }); err != nil {
		return nil, err
	}
	report("take the project's lock")
	deadline := time.Now().Add(wait)
	waiting := ""
	for {
		id, err := takeLease(ctx, c, project, image)
		if err == nil {
			return func() error {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				// by id: a lease that expired and was taken over is somebody else's now, and is not ours to remove.
				// A lease that is gone already is released (taken over after we expired, or removed by unlock), and one
				// being removed by another command is on its way out.
				err := c.API.ContainerRemove(cleanup, id, forceRemove)
				if err == nil || engine.IsNoSuchContainer(err) || isRemovalInProgress(err) {
					return nil
				}
				return fmt.Errorf("remove the project lock: %w", err)
			}, nil
		}
		var locked *LockedError
		if !asLocked(err, &locked) || !time.Now().Before(deadline) {
			return nil, err
		}
		if step := lockWaitStep(locked); step != waiting {
			waiting = step
			report(step)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func lockWaitStep(locked *LockedError) string {
	holder := locked.Holder
	if holder == "" {
		holder = "another egzo command"
	}
	return "wait for the project's lock (held by " + holder + ")"
}

func asLocked(err error, target **LockedError) bool {
	locked, ok := err.(*LockedError)
	if ok {
		*target = locked
	}
	return ok
}

// takeLease creates the lease container, replacing one that has expired or whose holder on this host is gone.
func takeLease(ctx context.Context, c *engine.Client, project, image string) (string, error) {
	for attempt := 0; attempt < 3; attempt++ {
		expires := time.Now().Add(LeaseTTL)
		id := engine.Identity{Project: project, Service: "lock", Kind: kindLock}
		labels := id.Labels()
		labels[engine.LabelLockHolder] = Holder()
		labels[engine.LabelLockExpires] = strconv.FormatInt(expires.Unix(), 10)
		for key, value := range selfLockLabels() {
			labels[key] = value
		}
		createCtx, stopCreate := context.WithTimeout(context.WithoutCancel(ctx), leaseCreateTimeout)
		created, err := c.API.ContainerCreate(createCtx,
			&container.Config{Image: image, Cmd: []string{"/egzo", "version"}, Labels: labels},
			&container.HostConfig{NetworkMode: "none"}, nil, nil, LockName(project))
		stopCreate()
		if err == nil {
			if ctx.Err() != nil {
				// The engine made the lease after the caller stopped. Its holder is this still-running process, so no liveness
				// check would take it over: remove it by id before returning, or it blocks the project for LeaseTTL.
				cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer stop()
				if removeErr := c.API.ContainerRemove(cleanup, created.ID, forceRemove); removeErr != nil && !engine.IsNoSuchContainer(removeErr) && !isRemovalInProgress(removeErr) {
					return "", errors.Join(ctx.Err(), fmt.Errorf("remove the project lock taken after the command stopped: %w", removeErr))
				}
				return "", ctx.Err()
			}
			return created.ID, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if !engine.IsNameConflict(err) {
			return "", fmt.Errorf("take the project lock: %w", err)
		}
		lease, found, inspectErr := readLease(ctx, c, project)
		if inspectErr != nil {
			return "", inspectErr
		}
		if !found {
			// The name is taken but there is nothing to read: the holder is removing its lease right now, and the engine
			// keeps the name until that is done. Trying again at once only conflicts again.
			return "", &LockedError{Project: project, Holder: "a command that is finishing", Expires: time.Now()}
		}
		if time.Now().Before(lease.until) && !holderGone(lease.labels) {
			return "", &LockedError{Project: project, Holder: lease.holder, Since: lease.since, Expires: lease.until}
		}
		// expired, or its holder is proven gone. Removed by the id that was read: another command may have replaced it
		// since, and that lease is live.
		if err := c.API.ContainerRemove(ctx, lease.id, forceRemove); err != nil {
			if engine.IsNoSuchContainer(err) {
				continue
			}
			// Another taker is removing the same expired lease: the engine answers that its removal is already in
			// progress. The lease is busy being taken over, not a reason to fail.
			if isRemovalInProgress(err) {
				return "", &LockedError{Project: project, Holder: "a command that is finishing", Expires: time.Now()}
			}
			return "", fmt.Errorf("take over the expired project lock: %w", err)
		}
	}
	return "", fmt.Errorf("take the project lock: the lease keeps changing hands")
}

// isRemovalInProgress says whether the engine refused to remove a container because another removal of it is under way.
func isRemovalInProgress(err error) bool {
	return err != nil && strings.Contains(err.Error(), "is already in progress")
}

type lease struct {
	id     string
	holder string
	labels map[string]string
	since  time.Time
	until  time.Time
}

func readLease(ctx context.Context, c *engine.Client, project string) (lease, bool, error) {
	inspected, err := c.API.ContainerInspect(ctx, LockName(project))
	if engine.IsNoSuchContainer(err) {
		return lease{}, false, nil
	}
	if err != nil {
		return lease{}, false, fmt.Errorf("inspect the project lock: %w", err)
	}
	since, _ := time.Parse(time.RFC3339Nano, inspected.Created)
	seconds, _ := strconv.ParseInt(inspected.Config.Labels[engine.LabelLockExpires], 10, 64)
	return lease{
		id:     inspected.ID,
		holder: inspected.Config.Labels[engine.LabelLockHolder],
		labels: inspected.Config.Labels,
		since:  since,
		until:  time.Unix(seconds, 0),
	}, true, nil
}

// Unlock removes the project's lock whoever holds it, and says who did. It is for a command that was killed.
func Unlock(ctx context.Context, c *engine.Client, project string) (holder string, wasLocked bool, err error) {
	found, ok, err := readLease(ctx, c, project)
	if err != nil || !ok {
		return "", false, err
	}
	if err := c.API.ContainerRemove(ctx, LockName(project), forceRemove); err != nil && !engine.IsNoSuchContainer(err) && !isRemovalInProgress(err) {
		return found.holder, true, fmt.Errorf("remove the project lock: %w", err)
	}
	return found.holder, true, nil
}
