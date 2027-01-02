// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func TestImageAtDigestKeepsTheRepositoryAndPinsTheDigest(t *testing.T) {
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cases := map[string]string{
		"alpine:3":                       "docker.io/library/alpine",
		"docker.io/library/alpine:3":     "docker.io/library/alpine",
		"ghcr.io/acme/tool:v1":           "ghcr.io/acme/tool",
		"example.com:5000/acme/tool:1.2": "example.com:5000/acme/tool",
		"alpine@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": "docker.io/library/alpine",
	}
	for ref, repository := range cases {
		got, err := ImageAtDigest(ref, digest)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		if want := repository + "@" + digest; got != want {
			t.Errorf("%s = %q, want %q", ref, got, want)
		}
	}
	if _, err := ImageAtDigest("alpine:3", "not-a-digest"); err == nil {
		t.Error("a digest that is not sha256 was accepted")
	}
}

func TestABundlePathStaysInsideTheBundle(t *testing.T) {
	for _, path := range []string{"run.sh", "sub/run.sh", "a/b/c.sh"} {
		if !safeJobPath(path) {
			t.Errorf("%q was refused", path)
		}
	}
	for _, path := range []string{"", "/run.sh", "../run.sh", "sub/../../run.sh", "sub//run.sh", "run\\sh", "dir/"} {
		if safeJobPath(path) {
			t.Errorf("%q was accepted", path)
		}
	}
}

func TestAJobRunsAsANonZeroUserOnEveryEngine(t *testing.T) {
	cases := map[string]string{
		"1000:1000": "1000:1000", // a rootful engine, the invoking user
		"0:0":       jobUser,     // a rootless engine: agents run as container root, a job must not
		"0:1000":    jobUser,
		"":          jobUser,
	}
	for published, want := range cases {
		if got := jobRunUser(published); got != want {
			t.Errorf("jobRunUser(%q) = %q, want %q", published, got, want)
		}
	}
	run := JobRun{Project: "p", User: "0:0", Token: "t", JobRun: hublink.JobRun{AgentID: "01JAB3C4D5E6F7G8H9JKMNPQRS", ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", AgentName: "coder-1",
		JobEvent: hublink.JobEvent{Template: "deploy", Request: strings.Repeat("a", 64), Image: "alpine@sha256:" + strings.Repeat("b", 64),
			Command: []string{"./run.sh"}}}}
	spec, err := jobContainer(run, "p_job_x", engine.Identity{Project: "p", Kind: kindJob})
	if err != nil {
		t.Fatal(err)
	}
	if spec.User != jobUser || strings.HasPrefix(spec.User, "0:") || spec.User == "0" {
		t.Errorf("a job on a rootless engine runs as %q, want the fixed non-zero %q", spec.User, jobUser)
	}
	if spec.PidsLimit != 0 || spec.NanoCPUs != 0 || spec.Memory != 0 || spec.MemorySwap != 0 {
		t.Errorf("a job without resources = pids %d cpus %d memory %d/%d, want no limits: defaults are resolved at approval, not at run time",
			spec.PidsLimit, spec.NanoCPUs, spec.Memory, spec.MemorySwap)
	}

	run.Resources = config.Resources{CPUs: 1.5, Memory: "256m", Pids: 64}
	spec, err = jobContainer(run, "p_job_x", engine.Identity{Project: "p", Kind: kindJob})
	if err != nil {
		t.Fatal(err)
	}
	if spec.NanoCPUs != 1_500_000_000 || spec.Memory != 256<<20 || spec.MemorySwap != spec.Memory || spec.PidsLimit != 64 {
		t.Errorf("job limits = cpus %d memory %d swap %d pids %d", spec.NanoCPUs, spec.Memory, spec.MemorySwap, spec.PidsLimit)
	}
	if got := spec.Tmpfs["/tmp"]; !strings.Contains(got, "size=134217728") {
		t.Errorf("/tmp tmpfs = %q, want half the memory limit (128 MiB)", got)
	}
	run.Resources = config.Resources{Pids: config.DefaultPids}
	spec, err = jobContainer(run, "p_job_x", engine.Identity{Project: "p", Kind: kindJob})
	if err != nil {
		t.Fatal(err)
	}
	if spec.PidsLimit != config.DefaultPids {
		t.Errorf("a job whose record holds the default pids = %d, want %d", spec.PidsLimit, config.DefaultPids)
	}
}

// copyTo runs copyJobContents against an engine whose archive endpoint is handle.
func copyTo(t *testing.T, files map[string]string, handle http.HandlerFunc) error {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			fmt.Fprint(w, "OK")
		case r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/containers/cid/archive"):
			handle(w, r)
		default:
			http.Error(w, "not faked: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := engine.Dial(context.Background(), engine.Target{Host: "tcp://" + strings.TrimPrefix(server.URL, "http://")})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	return copyJobContents(context.Background(), client, "cid", files)
}

func TestAJobsContentsAreTheHelperAndTheBundleAndAreNotHeldInMemory(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	var entries []string
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err = copyTo(t, map[string]string{"run.sh": "echo run", "lib/a.sh": "echo a"}, func(w http.ResponseWriter, r *http.Request) {
		for archive := tar.NewReader(r.Body); ; {
			header, err := archive.Next()
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Errorf("read the archive: %v", err)
				return
			}
			size, err := io.Copy(io.Discard, archive)
			if err != nil || size != header.Size {
				t.Errorf("%s: %d bytes of %d: %v", header.Name, size, header.Size, err)
			}
			if header.Name == "egzo" {
				if size != info.Size() {
					t.Errorf("the helper is %d bytes, want %d", size, info.Size())
				}
				size = 0 // the test binary's own, which changes
			}
			entries = append(entries, fmt.Sprintf("%s %o %d", header.Name, header.Mode, size))
		}
	})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(entries, ", "), "egzo 755 0, job 755 0, job/lib 755 0, job/lib/a.sh 555 6, job/run.sh 555 8"; got != want {
		t.Errorf("the archive has %q, want %q", got, want)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > uint64(info.Size())/2 {
		t.Errorf("the copy allocated %d bytes for a helper of %d: the archive is held in memory", allocated, info.Size())
	}
}

func TestACopyOfAJobsContentsThatFailsSaysWhy(t *testing.T) {
	err := copyTo(t, nil, func(w http.ResponseWriter, _ *http.Request) { // answers without reading the archive
		http.Error(w, `{"message":"no space left"}`, http.StatusInternalServerError)
	})
	if err == nil || !strings.Contains(err.Error(), "no space left") {
		t.Errorf("an engine that refuses the archive: %v", err)
	}
	err = copyTo(t, map[string]string{"../x": ""}, func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) })
	if err == nil || !strings.Contains(err.Error(), "not a relative path") {
		t.Errorf("a path outside the bundle: %v", err)
	}
}

func TestCleanupJobRemovesItsContainerAndNetwork(t *testing.T) {
	const job = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	var mu sync.Mutex
	var removed []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		path := r.URL.Path
		has := func(suffix string) bool { return strings.HasSuffix(path, suffix) }
		reply := func(code int, body any) {
			w.WriteHeader(code)
			if body != nil {
				_ = json.NewEncoder(w).Encode(body)
			}
		}
		switch {
		case has("/_ping"):
			fmt.Fprint(w, "OK")
		case r.Method == "GET" && has("/containers/json"):
			reply(200, []map[string]any{{"Id": "cid", "Names": []string{"/p-job-" + strings.ToLower(job)},
				"Labels": map[string]string{engine.LabelProject: "p", engine.LabelKind: kindJob, engine.LabelInstanceID: job}}})
		case r.Method == "POST" && has("/containers/cid/stop"):
			reply(204, nil)
		case r.Method == "DELETE" && has("/containers/cid"):
			mu.Lock()
			removed = append(removed, "container v="+r.URL.Query().Get("v"))
			mu.Unlock()
			reply(204, nil)
		case r.Method == "GET" && has("/networks"):
			reply(200, []map[string]any{{"Id": "nid", "Name": "p_job_" + strings.ToLower(job),
				"Labels": map[string]string{engine.LabelProject: "p", engine.LabelKind: kindJob, engine.LabelInstanceID: job}}})
		case r.Method == "POST" && has("/networks/nid/disconnect"):
			var body struct{ Container string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			removed = append(removed, "disconnect "+body.Container)
			mu.Unlock()
			reply(204, nil)
		case r.Method == "DELETE" && has("/networks/nid"):
			mu.Lock()
			removed = append(removed, "network")
			mu.Unlock()
			reply(204, nil)
		default:
			http.Error(w, "not faked: "+r.Method+" "+path, http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := engine.Dial(context.Background(), engine.Target{Host: "tcp://" + strings.TrimPrefix(server.URL, "http://")})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := CleanupJob(context.Background(), client, "p", job); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	got := strings.Join(removed, ",")
	for _, want := range []string{"container v=1", "disconnect p-control-1", "disconnect p-proxy-1", "network"} {
		if !strings.Contains(got, want) {
			t.Errorf("cleanup did %q, lacks %q", got, want)
		}
	}
}

func TestJobOutputOver8MBIsHashedWholeAndTheReplyIsTruncated(t *testing.T) {
	var stream bytes.Buffer
	whole := sha256.New()
	chunk := bytes.Repeat([]byte("o"), 1<<20)
	add := func(kind byte, payload []byte) {
		var header [8]byte
		header[0] = kind
		binary.BigEndian.PutUint32(header[4:], uint32(len(payload)))
		stream.Write(header[:])
		stream.Write(payload)
		_, _ = whole.Write(payload)
	}
	// Nine 1 MB frames alternating stdout and stderr: over the old 8 MB cap in total.
	for i := 0; i < 9; i++ {
		if i%2 == 0 {
			add(1, chunk)
		} else {
			add(2, bytes.Repeat([]byte("e"), 1<<20))
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			fmt.Fprint(w, "OK")
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/logs"):
			_, _ = w.Write(stream.Bytes())
		default:
			http.Error(w, "not faked: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := engine.Dial(context.Background(), engine.Target{Host: "tcp://" + strings.TrimPrefix(server.URL, "http://")})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	stdout, stderr, combined, hash, truncated := jobLogs(context.Background(), client, "cid")
	if want := hex.EncodeToString(whole.Sum(nil)); hash != want {
		t.Errorf("output hash = %s, want sha256 of all %d MB = %s", hash, 9, want)
	}
	if !truncated {
		t.Error("truncated = false, want true for a reply cut at 8 KB per stream")
	}
	if len(stdout) != jobReplyBytes || len(stderr) != jobReplyBytes {
		t.Errorf("reply kept stdout %d bytes, stderr %d bytes, want %d each", len(stdout), len(stderr), jobReplyBytes)
	}
	if strings.Trim(stdout, "o") != "" || strings.Trim(stderr, "e") != "" {
		t.Error("the reply did not keep the first bytes of each stream")
	}
	if len(combined) != 2*jobReplyBytes || strings.Count(combined, "o") != jobReplyBytes || strings.Count(combined, "e") != jobReplyBytes {
		t.Errorf("the combined clipped output kept %d bytes (%d o, %d e), want %d of each", len(combined), strings.Count(combined, "o"), strings.Count(combined, "e"), jobReplyBytes)
	}
}

func TestRetryUntilRetriesAndReturnsTheLastFailure(t *testing.T) {
	tries := 0
	err := RetryUntil(context.Background(), time.Second, time.Millisecond, func() (bool, error) {
		tries++
		if tries < 3 {
			return false, errors.New("not yet")
		}
		return true, nil
	})
	if err != nil || tries != 3 {
		t.Errorf("RetryUntil = %v after %d tries, want nil after 3", err, tries)
	}
	err = RetryUntil(context.Background(), 5*time.Millisecond, time.Millisecond, func() (bool, error) {
		return false, errors.New("still failing")
	})
	if err == nil || err.Error() != "still failing" {
		t.Errorf("RetryUntil on timeout = %v, want the last failure", err)
	}
	if err := RetryUntil(context.Background(), time.Second, time.Millisecond, func() (bool, error) {
		return true, errors.New("definite refusal")
	}); err == nil || err.Error() != "definite refusal" {
		t.Errorf("RetryUntil on a definite refusal = %v", err)
	}
}

func TestAJobGetsASSHHomeAndServerListOnlyWhenItsProfileNamesSSHServers(t *testing.T) {
	run := JobRun{Project: "p", User: "1000:1000", Token: "t", JobRun: hublink.JobRun{AgentID: "01JAB3C4D5E6F7G8H9JKMNPQRS", ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", AgentName: "coder-1",
		JobEvent: hublink.JobEvent{Template: "deploy", Request: strings.Repeat("a", 64), Image: "alpine@sha256:" + strings.Repeat("b", 64),
			Command: []string{"./run.sh"}}}}
	spec, err := jobContainer(run, "p_job_x", engine.Identity{Project: "p", Kind: kindJob})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, entry := range spec.Env {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	if env["HOME"] != "/tmp" || env["EGZO_JOB_SSH_SERVERS"] != "" {
		t.Errorf("a job without ssh servers has HOME %q and ssh servers %q", env["HOME"], env["EGZO_JOB_SSH_SERVERS"])
	}

	run.SSH = []string{"prod", "db"}
	spec, err = jobContainer(run, "p_job_x", engine.Identity{Project: "p", Kind: kindJob})
	if err != nil {
		t.Fatal(err)
	}
	env = map[string]string{}
	for _, entry := range spec.Env {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	if env["HOME"] != jobSSHDir || env["EGZO_JOB_SSH_SERVERS"] != "prod,db" {
		t.Errorf("a job with ssh servers has HOME %q and ssh servers %q, want %q and prod,db", env["HOME"], env["EGZO_JOB_SSH_SERVERS"], jobSSHDir)
	}
	if !strings.Contains(spec.Tmpfs["/run/egzo"], "rw") {
		t.Errorf("/run/egzo tmpfs = %q", spec.Tmpfs["/run/egzo"])
	}
}
