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
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/egzo-ai/egzo/internal/engine"
)

// A job's container (#366) is an agent's container with nothing extra: the same network, hosts, confinement, tmpfs and non-root
// user, made with the same helpers. It runs one bundle of files once, fetches the secrets its approved request named, and stops
// at the template's timeout. The bundle and egzo's helper are copied into it before it starts, and it is removed at its end.
const (
	// jobDir is where the bundle is: the working directory, and where a relative command names its file.
	jobDir = "/job"
	// jobSecretsDir is where the helper puts the fetched secrets: a tmpfs, never an image layer, never a volume.
	jobSecretsDir = "/run/egzo/secrets"
	// jobStateTmpfs holds the secrets: room for a few keys and connection strings, writable by the job's user alone through the
	// directory the helper makes. It is not an image layer, so nothing of it reaches the engine's disk.
	jobStateTmpfs = "rw,nosuid,size=4m,mode=1777"
	// maxJobOutput bounds what egzo reads of a job's output: its hash covers everything read, and the reply keeps the first
	// jobReplyBytes of each stream. A job that writes more is cut off, and the reply says so.
	maxJobOutput  = 8 << 20
	jobReplyBytes = 8 << 10
)

// JobContainer is the name of a job's container.
func JobContainer(project, id string) string { return project + "-job-" + strings.ToLower(id) }

// JobNetwork is the name of a job's network: its own, with the proxy and control attached, removed with the container.
func JobNetwork(project, id string) string { return project + "_job_" + strings.ToLower(id) }

// JobRun is an approved job as the link runs it: what control recorded, the proxy credential and the stand-ins.
type JobRun struct {
	Project  string
	ID       string
	Template string
	Request  string
	// Image is the repository at the digest the approval covers (ImageAtDigest).
	Image   string
	Command []string
	Files   map[string]string
	// Timeout is how long the container may run; the link enforces it, and kills the container at its end.
	Timeout time.Duration
	// Runtime is the OCI runtime the template names; empty is the engine's default.
	Runtime string
	// User is the fixed user jobs run as (published.User, as agents do): never root on a rootful engine.
	User string
	// Token is the job's proxy credential; the helper fetches its secrets with it once.
	Token string
	// StandIns maps each approved service's placeholder variable to the job's stand-in.
	StandIns map[string]string
	// Dir is the project directory, for the labels only.
	Dir string
}

// JobOutcome is how a job ended: the exit code of its command (or of egzo's helper when it never ran), the captured output, and
// a hash of all of it.
type JobOutcome struct {
	Exit   int
	Stdout string
	Stderr string
	// OutputHash is sha256 over the bytes of both streams in the order the engine gave them, before truncation.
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
	// Preparing is not the run: a kill must not cut an engine call in half and leave its network or container behind. The setup
	// is bounded on its own, and the kill is checked before the command starts.
	setup, stopSetup := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer stopSetup()
	if err := EnsureImage(setup, c, run.Image); err != nil {
		return JobOutcome{}, err
	}
	identity := engine.Identity{Project: run.Project, Service: run.Template, Kind: kindJob, ProjectDir: run.Dir, InstanceID: run.ID}
	network := JobNetwork(run.Project, run.ID)
	if _, err := c.API.NetworkCreate(setup, network, engine.NetworkOptions(true, identity.Labels())); err != nil {
		// A canceled request can still have made the network on the engine: remove what may be there, and nothing more.
		cleanup, stop := context.WithTimeout(context.WithoutCancel(setup), 10*time.Second)
		defer stop()
		_ = c.API.NetworkRemove(cleanup, network) // best effort cleanup
		return JobOutcome{}, fmt.Errorf("create the job's network: %w", err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer stop()
		// The sidecars are on the job's network, and an engine refuses to remove a network that still has endpoints. Its own
		// endpoint bookkeeping can lag the container's removal by a moment, so try again briefly.
		for deadline := time.Now().Add(5 * time.Second); ; {
			for _, sidecar := range []string{"control", "proxy"} {
				_ = c.API.NetworkDisconnect(cleanup, network, run.Project+"-"+sidecar+"-1", true) // best effort cleanup
			}
			if err := c.API.NetworkRemove(cleanup, network); err == nil || time.Now().After(deadline) {
				if err != nil && out != nil {
					fmt.Fprintf(out, "remove the job's network %s: %v\n", network, err)
				}
				break
			}
			select {
			case <-cleanup.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()
	// The job reaches the proxy and control as an agent does, and nothing else.
	for _, sidecar := range []string{"control", "proxy"} {
		if err := connectSidecar(setup, c, network, run.Project+"-"+sidecar+"-1", sidecar); err != nil {
			return JobOutcome{}, fmt.Errorf("attach %s to the job's network: %w", sidecar, err)
		}
	}
	spec := jobContainer(run, network, identity)
	id, err := createContainerSpec(setup, c, spec, "")
	if err != nil {
		return JobOutcome{}, fmt.Errorf("create the job's container: %w", err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		timeout := stopTimeoutSeconds
		_ = c.API.ContainerStop(cleanup, id, container.StopOptions{Timeout: &timeout}) // best effort cleanup
		_ = c.API.ContainerRemove(cleanup, id, container.RemoveOptions{Force: true})   // best effort cleanup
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
	stdout, stderr, hash, truncated := jobLogs(cleanup, c, id)
	outcome.Stdout, outcome.Stderr, outcome.OutputHash, outcome.Truncated = stdout, stderr, hash, truncated
	return outcome, nil
}

// jobContainer is a job's container as an agent's is made: the same network namespace rules, confinement, tmpfs and hosts.
func jobContainer(run JobRun, network string, identity engine.Identity) ContainerSpec {
	env := proxyEnv(run.Project, run.ID, run.Token)
	env["EGZO_JOB_REQUEST"] = run.Request
	env["EGZO_JOB_SECRETS"] = jobSecretsDir
	env["EGZO_JOB_BUNDLE"] = jobDir
	env["HOME"] = "/tmp"
	for name, value := range run.StandIns {
		env[name] = value
	}
	tmpfs := map[string]string{"/tmp": agentTmpfsSize(0), "/var/tmp": agentTmpfsSize(0), "/run/egzo": jobStateTmpfs}
	return ContainerSpec{
		Name:  JobContainer(run.Project, run.ID),
		Image: run.Image,
		// egzo's helper fetches the secrets, then the command replaces it; the image's own entrypoint never runs.
		Entrypoint:    []string{"/egzo"},
		SetEntrypoint: true,
		Cmd:           append([]string{"job", "run", "--"}, run.Command...),
		User:          run.User,
		Env:           envList(env),
		Mounts:        []MountSpec{{Source: run.Project + "_ca", Target: caAgentDir, ReadOnly: true}},
		Tmpfs:         tmpfs,
		Network:       network,
		WorkingDir:    jobDir,
		Init:          true,
		PidsLimit:     defaultAgentPids,
		Runtime:       run.Runtime,
		Identity:      identity,
	}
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
// covers the two streams in the order the engine sent them, before any truncation (up to maxJobOutput).
func jobLogs(ctx context.Context, c *engine.Client, id string) (stdout, stderr, hash string, truncated bool) {
	reader, err := c.API.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return "", "", "", false
	}
	defer func() { _ = reader.Close() }() // read only
	output := &jobOutput{sum: sha256.New()}
	out, errs := &bytes.Buffer{}, &bytes.Buffer{}
	_, _ = engine.Demux(&cappedStream{output: output, keep: out, limit: jobReplyBytes},
		&cappedStream{output: output, keep: errs, limit: jobReplyBytes}, reader)
	return out.String(), errs.String(), hex.EncodeToString(output.sum.Sum(nil)), output.truncated
}

type jobOutput struct {
	sum       stdhash.Hash
	total     int
	truncated bool
}

type cappedStream struct {
	output *jobOutput
	keep   *bytes.Buffer
	limit  int
}

func (s *cappedStream) Write(p []byte) (int, error) {
	n := len(p)
	if s.output.total < maxJobOutput {
		chunk := p
		if room := maxJobOutput - s.output.total; len(chunk) > room {
			chunk = chunk[:room]
			s.output.truncated = true
		}
		_, _ = s.output.sum.Write(chunk)
	}
	s.output.total += n
	if s.output.total > maxJobOutput {
		s.output.truncated = true
	}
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
	return n, nil // the engine's stream is never refused: what is past the limit is counted, not written
}

// helperBinary is egzo's own binary, read once: the link copies it into every job so the job's image needs no egzo changes.
var helperBinary struct {
	once sync.Once
	data []byte
	err  error
}

func readHelperBinary() ([]byte, error) {
	helperBinary.once.Do(func() {
		executable, err := os.Executable()
		if err != nil {
			helperBinary.err = err
			return
		}
		helperBinary.data, helperBinary.err = os.ReadFile(executable)
	})
	return helperBinary.data, helperBinary.err
}

// copyJobContents puts egzo's helper and the bundle in a created container: the helper at /egzo, the bundle at /job. The files
// are root-owned and read-only to everyone else, so the job's user can run them and cannot change them; the container's only
// writable places are its tmpfs.
func copyJobContents(ctx context.Context, c *engine.Client, id string, files map[string]string) error {
	helper, err := readHelperBinary()
	if err != nil {
		return fmt.Errorf("read egzo's binary to run the job: %w", err)
	}
	var buffer bytes.Buffer
	archive := tar.NewWriter(&buffer)
	write := func(header *tar.Header, content []byte) error {
		if err := archive.WriteHeader(header); err != nil {
			return err
		}
		_, err := archive.Write(content)
		return err
	}
	if err := write(&tar.Header{Name: "egzo", Mode: 0o755, Size: int64(len(helper)), Typeflag: tar.TypeReg}, helper); err != nil {
		return err
	}
	dirs := map[string]bool{jobDir: true}
	paths := make([]string, 0, len(files))
	for name := range files {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	for _, name := range paths {
		if !safeJobPath(name) {
			return fmt.Errorf("bundle file %q is not a relative path inside the bundle", name)
		}
		for dir := path.Dir(path.Join(jobDir, name)); dir != "/" && dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	ordered := make([]string, 0, len(dirs))
	for dir := range dirs {
		ordered = append(ordered, dir)
	}
	sort.Strings(ordered)
	for _, dir := range ordered {
		if err := write(&tar.Header{Name: strings.TrimPrefix(dir, "/"), Mode: 0o755, Typeflag: tar.TypeDir}, nil); err != nil {
			return err
		}
	}
	for _, name := range paths {
		header := &tar.Header{Name: path.Join("job", name), Mode: 0o555, Size: int64(len(files[name])), Typeflag: tar.TypeReg}
		if err := write(header, []byte(files[name])); err != nil {
			return err
		}
	}
	if err := archive.Close(); err != nil {
		return err
	}
	if err := c.API.CopyToContainer(ctx, id, "/", &buffer, container.CopyToContainerOptions{}); err != nil {
		return fmt.Errorf("put the bundle in the job's container: %w", err)
	}
	return nil
}

// safeJobPath reports whether a bundle path stays inside the bundle. Control checks the same; this is the second gate, since the
// path becomes a tar entry.
func safeJobPath(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\x00\\") || strings.HasSuffix(name, "/") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
