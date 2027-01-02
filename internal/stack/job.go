// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	stdhash "hash"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/names"
)

// A job's container (#366) is an agent's container with nothing extra: the same network, hosts, confinement, tmpfs and non-root
// user, made with the same helpers. It runs one bundle of files once, fetches the secrets its approved request named, and stops
// at the template's timeout. The bundle and egzo's helper are copied into it before it starts, and it is removed at its end.
const (
	// jobDir is where the bundle is: the working directory, and where a relative command names its file.
	jobDir = "/job"
	// jobSecretsDir is where the helper puts the fetched secrets: a tmpfs, never an image layer, never a volume.
	jobSecretsDir = "/run/egzo/secrets"
	// jobSSHDir is the job's home when its profile names ssh servers: the helper writes the ssh config and identity under it.
	// It is a tmpfs like the secrets, never an image layer, never a volume.
	jobSSHDir = "/run/egzo/ssh"
	// jobStateTmpfs holds the secrets: room for a few keys and connection strings, writable by the job's user alone through the
	// directory the helper makes. It is not an image layer, so nothing of it reaches the engine's disk.
	jobStateTmpfs = "rw,nosuid,size=4m,mode=1777"
	// jobUser is the uid:gid a job runs as when the published user is root (a rootless engine, where container root is the
	// invoking user on the host). A job has no host-mounted writable path, and its copied bundle and helper are owned by container
	// root, so running it as a non-zero subordinate uid keeps them immutable for the job on every engine. 65532 is nobody's
	// well-known id and fits a default subordinate range (65536 ids from 100000).
	jobUser = "65532:65532"
	// jobReplyBytes is how much of each stream the reply keeps. The hash covers all of the output, however long; when a stream
	// is cut for the reply, the reply says so.
	jobReplyBytes = 8 << 10
)

// JobContainer is the name of a job's container.
func JobContainer(project, id string) string { return project + "-job-" + strings.ToLower(id) }

// JobNetwork is the name of a job's network: its own, with the proxy and control attached, removed with the container.
func JobNetwork(project, id string) string { return project + "_job_" + strings.ToLower(id) }

// JobRun is an approved job as the link runs it: what control recorded (hublink.JobRun, whose Image is the repository at the
// digest the approval covers), the timeout parsed, the proxy credential and the stand-ins.
type JobRun struct {
	Project string
	// JobRun is the approved record: its Resources are the effective limits control resolved (including the default pids),
	// and the stack applies exactly those, with no run-time default of its own.
	hublink.JobRun
	// Timeout is how long the container may run; the link enforces it, and kills the container at its end.
	Timeout time.Duration
	// User is the user agents run as (published.User): the job's own fixed non-root user is picked from it by jobRunUser, so it
	// is never root inside the container, rootless engines included.
	User string
	// Token is the job's proxy credential; the helper fetches its secrets with it once.
	Token string
	// StandIns maps each approved service's placeholder variable to the job's stand-in.
	StandIns map[string]string
	// SSH are the names of the ssh servers of the job template's egress profile, sorted; empty when the profile names none.
	// The helper writes the ssh config and identity for them into the job's tmpfs, only when there are some.
	SSH []string
	// Dir is the project directory, for the labels only.
	Dir string
}

// JobOutcome is how a job ended: the exit code of its command (or of egzo's helper when it never ran), the captured output, and
// a hash of all of it.
type JobOutcome struct {
	Exit   int
	Stdout string
	Stderr string
	// Output is what the link reports to the hub: the first jobReplyBytes of each stream, in the order the engine gave them.
	Output string
	// OutputHash is sha256 over all the bytes of both streams in the order the engine gave them, before the reply truncates them.
	OutputHash string
	Truncated  bool
	// Killed is set when the timeout, or an approver, ended the container.
	Killed   bool
	TimedOut bool
}

// RunJob makes a job's container, runs it once, and removes it and its network. The bundle and egzo's own binary are copied into
// the container before it starts, so the image needs no egzo changes and the engine may be on another machine. The context ends
// the job early (a person killed it); the template's timeout always does.
func RunJob(ctx context.Context, c *engine.Client, run JobRun, out io.Writer) (JobOutcome, error) {
	if ctx.Err() != nil {
		return JobOutcome{Exit: -1, Killed: true}, nil // killed before it began
	}
	// Preparing is not the run: a kill must not cut an engine call in half. The setup follows ctx so a kill aborts a long
	// preparation promptly, and is bounded on its own; the cleanups run on a fresh context, so what was half-made is removed,
	// and the kill is checked again before the command starts.
	setup, stopSetup := context.WithTimeout(ctx, 5*time.Minute)
	defer stopSetup()
	if err := EnsureImage(setup, c, run.Image); err != nil {
		return JobOutcome{}, err
	}
	identity := engine.Identity{Project: run.Project, Service: run.Template, Kind: kindJob, ProjectDir: run.Dir, InstanceID: run.ID}
	network := JobNetwork(run.Project, run.ID)
	removeNetwork, err := sidecarNetwork(setup, c, run.Project, network, identity)
	if err != nil {
		// A canceled request can still have made the network on the engine, sometimes a moment after it returns: remove
		// what may be there, and nothing more.
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		_ = cleanupPartialJob(cleanup, c, run.Project, run.ID) // best effort cleanup
		stop()
		return JobOutcome{}, fmt.Errorf("create the job's network: %w", err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer stop()
		if err := removeNetwork(cleanup); err != nil && out != nil {
			fmt.Fprintf(out, "remove the job's network %s: %v\n", network, err)
		}
	}()
	spec, err := jobContainer(run, network, identity)
	if err != nil {
		return JobOutcome{}, err
	}
	id, err := createContainerSpec(setup, c, spec, "")
	if err != nil {
		if ctx.Err() != nil { // a kill cancelled a create that may have made the container: remove it by its labels
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
			_ = cleanupPartialJob(cleanup, c, run.Project, run.ID)
			stop()
		}
		return JobOutcome{}, fmt.Errorf("create the job's container: %w", err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer stop()
		if err := removeJobContainer(cleanup, c, id); err != nil && out != nil {
			fmt.Fprintf(out, "remove the job's container %s: %v\n", id, err)
		}
	}()
	if err := copyJobContents(setup, c, id, run.Files); err != nil {
		return JobOutcome{}, err
	}
	if ctx.Err() != nil {
		return JobOutcome{Exit: -1, Killed: true}, nil // killed while it was being prepared: the command never runs
	}
	if err := c.API.ContainerStart(setup, id, container.StartOptions{}); err != nil {
		return JobOutcome{}, fmt.Errorf("start the job's container: %w", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, run.Timeout)
	defer cancel()
	outcome := JobOutcome{}
	exit, killed, err := waitJob(runCtx, c, id)
	if err != nil {
		return JobOutcome{}, err
	}
	outcome.Exit, outcome.Killed = int(exit), killed
	outcome.TimedOut = killed && ctx.Err() == nil

	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	stdout, stderr, output, hash, truncated := jobLogs(cleanup, c, id)
	outcome.Stdout, outcome.Stderr, outcome.Output, outcome.OutputHash, outcome.Truncated = stdout, stderr, output, hash, truncated
	return outcome, nil
}

// jobFilters selects the engine resources labelled for one job.
func jobFilters(project, job string) filters.Args {
	return filters.NewArgs(
		filters.Arg("label", engine.LabelProject+"="+project),
		filters.Arg("label", engine.LabelKind+"="+kindJob),
		filters.Arg("label", engine.LabelInstanceID+"="+job),
	)
}

// CleanupJob removes whatever a job left on the engine: its containers, found by the job's labels, and its networks after
// detaching the sidecars. It is idempotent: absent resources are fine. The link calls it on startup for a job that was running
// when the previous link died, and run's own cleanup follows the same shape.
func CleanupJob(ctx context.Context, c *engine.Client, project, job string) error {
	filters := jobFilters(project, job)
	containers, err := c.API.ContainerList(ctx, container.ListOptions{All: true, Filters: filters})
	if err != nil {
		return fmt.Errorf("list the job's containers: %w", err)
	}
	for _, item := range containers {
		if err := removeJobContainer(ctx, c, item.ID); err != nil {
			return fmt.Errorf("remove the job's container: %w", err)
		}
	}
	networks, err := c.API.NetworkList(ctx, network.ListOptions{Filters: filters})
	if err != nil {
		return fmt.Errorf("list the job's networks: %w", err)
	}
	for _, item := range networks {
		if err := removeSidecarNetwork(ctx, c, project, item.ID); err != nil {
			return fmt.Errorf("remove the job's network %s: %w", item.Name, err)
		}
	}
	return nil
}

// cleanupPartialJob removes what a cancelled preparation may have left. A create the engine had already accepted can appear
// a moment after its cancelled request returned, so it checks again briefly before declaring the engine clean.
func cleanupPartialJob(ctx context.Context, c *engine.Client, project, job string) error {
	quiet := 0
	return RetryUntil(ctx, 5*time.Second, 200*time.Millisecond, func() (bool, error) {
		if err := CleanupJob(ctx, c, project, job); err != nil {
			return true, err
		}
		exists, err := jobResourcesExist(ctx, c, project, job)
		if err != nil {
			return true, err
		}
		if exists {
			quiet = 0
			return false, fmt.Errorf("the job's resources are still on the engine")
		}
		quiet++
		return quiet >= 2, nil
	})
}

// jobResourcesExist reports whether any container or network labelled for the job is on the engine now.
func jobResourcesExist(ctx context.Context, c *engine.Client, project, job string) (bool, error) {
	filters := jobFilters(project, job)
	containers, err := c.API.ContainerList(ctx, container.ListOptions{All: true, Filters: filters})
	if err != nil {
		return false, fmt.Errorf("list the job's containers: %w", err)
	}
	if len(containers) > 0 {
		return true, nil
	}
	networks, err := c.API.NetworkList(ctx, network.ListOptions{Filters: filters})
	if err != nil {
		return false, fmt.Errorf("list the job's networks: %w", err)
	}
	return len(networks) > 0, nil
}

// removeJobContainer stops and force-removes a job's container, retrying briefly while the engine still reports it (and
// treating a container that is already gone as success). Every end of a job uses it, so no container is left behind.
func removeJobContainer(ctx context.Context, c *engine.Client, id string) error {
	return RetryUntil(ctx, 45*time.Second, 200*time.Millisecond, func() (bool, error) {
		timeout := stopTimeoutSeconds
		_ = c.API.ContainerStop(ctx, id, container.StopOptions{Timeout: &timeout}) // best effort: removal kills it anyway
		err := c.API.ContainerRemove(ctx, id, forceRemove)
		if err == nil || engine.IsNoSuchContainer(err) {
			return true, nil
		}
		return false, err
	})
}

// jobContainer is a job's container as an agent's is made: the same network namespace rules, confinement, tmpfs, limits and
// hosts.
func jobContainer(run JobRun, network string, identity engine.Identity) (ContainerSpec, error) {
	env := proxyEnv(run.Project, run.ID, run.Token)
	env["EGZO_JOB_REQUEST"] = run.Request
	env["EGZO_JOB_SECRETS"] = jobSecretsDir
	env["EGZO_JOB_BUNDLE"] = jobDir
	env["HOME"] = "/tmp"
	if len(run.SSH) > 0 {
		// The job has no home of its own. When its profile names ssh servers, give it a writable tmpfs as HOME (the passwd entry
		// follows HOME) and tell the helper which servers to write, so ssh finds ~/.ssh/config there.
		env["HOME"] = jobSSHDir
		env["EGZO_JOB_SSH_SERVERS"] = strings.Join(run.SSH, ",")
	}
	for name, value := range run.StandIns {
		env[name] = value
	}
	spec := ContainerSpec{
		Name:  JobContainer(run.Project, run.ID),
		Image: run.Image,
		// egzo's helper fetches the secrets, then the command replaces it; the image's own entrypoint never runs.
		Entrypoint:    []string{"/egzo"},
		SetEntrypoint: true,
		Cmd:           append([]string{"job", "run", "--"}, run.Command...),
		User:          jobRunUser(run.User),
		Env:           envList(env),
		Mounts:        []MountSpec{{Source: run.Project + "_ca", Target: caAgentDir, ReadOnly: true}},
		Network:       network,
		WorkingDir:    jobDir,
		Init:          true,
		Runtime:       run.Runtime,
		Identity:      identity,
	}
	// The approved resource limits, and nothing else: control resolved every default (including the default pids) into the
	// record before hashing and approval, so the container applies exactly what the person approved. Its /tmp and /var/tmp are
	// sized from its memory limit.
	if err := spec.applyResources(fmt.Sprintf("job %s", run.ID), run.Resources); err != nil {
		return spec, err
	}
	spec.Tmpfs["/run/egzo"] = jobStateTmpfs
	return spec, nil
}

// jobRunUser is the uid:gid a job's command runs as. On a rootful engine that is the agents' user (published.User, never root);
// on a rootless one agents run as container root so host-owned files stay theirs, but a job has no host-owned writable path:
// it runs as the fixed non-root jobUser, so container-root-owned /job and /egzo stay immutable for it.
func jobRunUser(published string) string {
	uid, _, _ := strings.Cut(published, ":")
	if uid == "" || uid == "0" {
		return jobUser
	}
	return published
}

// waitJob waits for the container to end, or kills it when ctx does. An engine can report the exit after the kill, so a killed
// job's code is the one the engine gives it.
func waitJob(ctx context.Context, c *engine.Client, id string) (exit int64, killed bool, err error) {
	waiting, errs := c.API.ContainerWait(ctx, id, container.WaitConditionNotRunning)
	select {
	case result := <-waiting:
		return result.StatusCode, false, nil
	case err := <-errs:
		return -1, false, err
	case <-ctx.Done():
	}
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer stop()
	_ = c.API.ContainerKill(cleanup, id, "SIGKILL") // best effort: the container may have ended as the context did
	waiting, errs = c.API.ContainerWait(cleanup, id, container.WaitConditionNotRunning)
	select {
	case result := <-waiting:
		return result.StatusCode, true, nil
	case err := <-errs:
		// The kill stands; an engine that cannot say the code has nothing more to tell.
		if err != nil {
			return -1, true, nil
		}
		return -1, true, nil
	case <-cleanup.Done():
		return -1, true, nil
	}
}

// jobLogs reads what the job wrote, hashes all of it, and keeps the first jobReplyBytes of each stream for the reply. The hash
// covers the two streams in the order the engine sent them, before any reply truncation.
func jobLogs(ctx context.Context, c *engine.Client, id string) (stdout, stderr, combined, hash string, truncated bool) {
	reader, err := c.API.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return "", "", "", "", false
	}
	defer func() { _ = reader.Close() }() // read only
	output := &jobOutput{sum: sha256.New()}
	out, errs, both := &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{}
	_, _ = engine.Demux(&cappedStream{output: output, keep: out, combined: both, limit: jobReplyBytes},
		&cappedStream{output: output, keep: errs, combined: both, limit: jobReplyBytes}, reader)
	return out.String(), errs.String(), both.String(), hex.EncodeToString(output.sum.Sum(nil)), output.truncated
}

type jobOutput struct {
	sum       stdhash.Hash
	truncated bool
}

type cappedStream struct {
	output   *jobOutput
	keep     *bytes.Buffer
	combined *bytes.Buffer // what each stream kept, interleaved in the order the engine gave it
	limit    int
}

func (s *cappedStream) Write(p []byte) (int, error) {
	n := len(p)
	_, _ = s.output.sum.Write(p) // the hash covers all of the output, past the reply's limit included
	room := s.limit - s.keep.Len()
	if room <= 0 {
		if n > 0 {
			s.output.truncated = true
		}
		return n, nil
	}
	if len(p) > room {
		p = p[:room]
		s.output.truncated = true
	}
	_, _ = s.keep.Write(p)
	if s.combined != nil {
		_, _ = s.combined.Write(p)
	}
	return n, nil // the engine's stream is never refused: what is past the limit is counted, not written
}

// copyJobContents puts egzo's helper and the bundle in a created container: the helper at /egzo, the bundle at /job. The helper is
// egzo's own binary, so the job's image needs no egzo changes. The archive goes to the engine as it is written and is never whole in
// memory: the binary is ~25 MB, and the link has 256 MB for everything.
func copyJobContents(ctx context.Context, c *engine.Client, id string, files map[string]string) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find egzo's binary to run the job: %w", err)
	}
	helper, err := os.Open(executable)
	if err != nil {
		return fmt.Errorf("read egzo's binary to run the job: %w", err)
	}
	defer func() { _ = helper.Close() }() // read only
	info, err := helper.Stat()
	if err != nil {
		return fmt.Errorf("read egzo's binary to run the job: %w", err)
	}
	reader, writer := io.Pipe()
	written := make(chan struct{})
	go func() {
		defer close(written)
		_ = writer.CloseWithError(writeJobArchive(writer, helper, info.Size(), files)) // never fails; the copy below reports the error
	}()
	err = c.API.CopyToContainer(ctx, id, "/", reader, container.CopyToContainerOptions{})
	_ = reader.Close() // never fails; ends the writer when the engine stopped reading early
	<-written
	if err != nil {
		return fmt.Errorf("put the bundle in the job's container: %w", err)
	}
	return nil
}

// writeJobArchive writes the tar copyJobContents sends. The files are root-owned and read-only to everyone else, so the job's user
// can run them and cannot change them; the container's only writable places are its tmpfs.
func writeJobArchive(out io.Writer, helper io.Reader, helperSize int64, files map[string]string) error {
	archive := tar.NewWriter(out)
	write := func(header *tar.Header, content io.Reader) error {
		if err := archive.WriteHeader(header); err != nil {
			return err
		}
		_, err := io.Copy(archive, content)
		return err
	}
	dirs := map[string]bool{jobDir: true}
	paths := make([]string, 0, len(files))
	for name := range files {
		if !safeJobPath(name) {
			return fmt.Errorf("bundle file %q is not a relative path inside the bundle", name)
		}
		paths = append(paths, name)
		for dir := path.Dir(path.Join(jobDir, name)); dir != "/" && dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	sort.Strings(paths)
	ordered := make([]string, 0, len(dirs))
	for dir := range dirs {
		ordered = append(ordered, dir)
	}
	sort.Strings(ordered)
	if err := write(&tar.Header{Name: "egzo", Mode: 0o755, Size: helperSize, Typeflag: tar.TypeReg}, helper); err != nil {
		return err
	}
	for _, dir := range ordered {
		if err := write(&tar.Header{Name: strings.TrimPrefix(dir, "/"), Mode: 0o755, Typeflag: tar.TypeDir}, strings.NewReader("")); err != nil {
			return err
		}
	}
	for _, name := range paths {
		header := &tar.Header{Name: path.Join("job", name), Mode: 0o555, Size: int64(len(files[name])), Typeflag: tar.TypeReg}
		if err := write(header, strings.NewReader(files[name])); err != nil {
			return err
		}
	}
	return archive.Close()
}

// safeJobPath reports whether a bundle path stays inside the bundle. Control checks the same; this is the second gate, since the
// path becomes a tar entry.
func safeJobPath(name string) bool { return names.BundlePath(name) == "" }
