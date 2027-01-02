// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"

	"github.com/egzo-ai/egzo/internal/engine"
)

// fakeEngine is just enough of the Docker API for the lock: containers created under a name, which is unique.
type fakeEngine struct {
	mu            sync.Mutex
	containers    map[string]map[string]string // id -> labels
	created       map[string]time.Time         // id -> creation time
	names         map[string]string            // name -> id
	deleteBusy    map[string]bool              // id -> answer that its removal is already in progress
	missingImage  bool                         // image inspect answers not found until it is pulled
	pulls         int                          // image pulls asked of the engine
	createEntered chan<- struct{}              // create announces itself here before it answers
	createRelease <-chan struct{}              // create waits for this before it answers
	next          int
}

func newFakeEngine(t *testing.T) (*engine.Client, *fakeEngine) {
	t.Helper()
	fake := &fakeEngine{containers: map[string]map[string]string{}, created: map[string]time.Time{}, names: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(server.Close)
	api, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	return &engine.Client{API: api}, fake
}

func (f *fakeEngine) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v1.45")
	if path == "/containers/create" {
		if f.createEntered != nil {
			f.createEntered <- struct{}{}
		}
		if f.createRelease != nil {
			<-f.createRelease
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(code int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(body)
	}
	switch {
	case strings.HasPrefix(path, "/images/") && r.Method == http.MethodGet:
		if f.missingImage {
			reply(404, map[string]string{"message": "No such image: " + strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")})
			return
		}
		reply(200, map[string]any{"Id": "sha256:abc"})
	case path == "/images/create" && r.Method == http.MethodPost:
		f.pulls++
		f.missingImage = false
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, `{"status":"pulled"}`)
	case path == "/containers/create":
		name := r.URL.Query().Get("name")
		if _, taken := f.names[name]; taken {
			reply(409, map[string]string{"message": "Conflict. The container name is already in use"})
			return
		}
		var body struct{ Labels map[string]string }
		json.NewDecoder(r.Body).Decode(&body)
		f.next++
		id := "id" + strconv.Itoa(f.next)
		f.containers[id], f.names[name] = body.Labels, id
		f.created[id] = time.Now()
		reply(201, map[string]any{"Id": id})
	case strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
		key := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
		id, ok := f.names[key]
		if !ok {
			id = key
		}
		labels, found := f.containers[id]
		if !found {
			reply(404, map[string]string{"message": "No such container: " + key})
			return
		}
		created := ""
		if at, ok := f.created[id]; ok {
			created = at.Format(time.RFC3339Nano)
		}
		reply(200, map[string]any{"Id": id, "Created": created, "Config": map[string]any{"Labels": labels}})
	case strings.HasPrefix(path, "/containers/") && r.Method == http.MethodDelete:
		key := strings.TrimPrefix(path, "/containers/")
		id, ok := f.names[key]
		if !ok {
			id = key
		}
		if _, found := f.containers[id]; !found {
			reply(404, map[string]string{"message": "No such container: " + key})
			return
		}
		if f.deleteBusy[id] {
			delete(f.deleteBusy, id)
			reply(409, map[string]string{"message": "removal of container " + id + " is already in progress"})
			return
		}
		delete(f.containers, id)
		for name, owner := range f.names {
			if owner == id {
				delete(f.names, name)
			}
		}
		w.WriteHeader(204)
	default:
		reply(404, map[string]string{"message": "not faked: " + r.Method + " " + path})
	}
}

func (f *fakeEngine) holds(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.names[name]
	return ok
}

func TestOnlyOneCommandChangesAProjectAtATime(t *testing.T) {
	c, fake := newFakeEngine(t)
	ctx := context.Background()
	release, err := Lock(ctx, c, "proj", "egzo:test")
	if err != nil {
		t.Fatal(err)
	}
	if !fake.holds("proj.lock") {
		t.Fatal("the lease is not a container named <project>.lock")
	}
	_, err = Lock(ctx, c, "proj", "egzo:test")
	var locked *LockedError
	if !asLocked(err, &locked) || !strings.Contains(err.Error(), "another egzo command") || !strings.Contains(err.Error(), "egzo project unlock") {
		t.Fatalf("a second lock on the same project: %v", err)
	}
	if other, err := Lock(ctx, c, "other", "egzo:test"); err != nil {
		t.Errorf("another project was blocked: %v", err)
	} else if err := other(); err != nil {
		t.Errorf("release other: %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if fake.holds("proj.lock") {
		t.Fatal("the lease was not removed on release")
	}
	again, err := Lock(ctx, c, "proj", "egzo:test")
	if err != nil {
		t.Fatalf("the lock was not released: %v", err)
	}
	if err := again(); err != nil {
		t.Errorf("release again: %v", err)
	}
}

func TestLockWaitWithProgressReportsAPullOnlyWhenTheImageIsMissing(t *testing.T) {
	c, fake := newFakeEngine(t)
	ctx := context.Background()
	var steps []string
	release, err := LockWaitWithProgress(ctx, c, "proj", "egzo:test", time.Second, func(step string) { steps = append(steps, step) })
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if fake.pulls != 0 || !slices.Equal(steps, []string{"take the project's lock"}) {
		t.Errorf("an image that is there: pulls = %d, steps = %q", fake.pulls, steps)
	}

	fake.missingImage = true
	steps = nil
	release, err = LockWaitWithProgress(ctx, c, "proj", "egzo:test", time.Second, func(step string) { steps = append(steps, step) })
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	want := []string{"pull image egzo:test", "take the project's lock"}
	if fake.pulls != 1 || !slices.Equal(steps, want) {
		t.Errorf("an image that is missing: pulls = %d, steps = %q, want %q", fake.pulls, steps, want)
	}
}

func TestLockWaitWithProgressNamesTheHolderWhenAnotherCommandHoldsTheLock(t *testing.T) {
	c, fake := newFakeEngine(t)
	holder := "egzo 0.25.0, pid 4242 on builder"
	fake.names["proj.lock"], fake.containers["held"] = "held", map[string]string{
		engine.LabelLockHolder: holder, engine.LabelLockExpires: strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10),
	}
	var steps []string
	_, err := LockWaitWithProgress(context.Background(), c, "proj", "egzo:test", 300*time.Millisecond, func(step string) { steps = append(steps, step) })
	var locked *LockedError
	if !asLocked(err, &locked) {
		t.Fatalf("a held lock: %v", err)
	}
	want := []string{"take the project's lock", "wait for the project's lock (held by " + holder + ")"}
	if !slices.Equal(steps, want) {
		t.Errorf("steps = %q, want %q", steps, want)
	}
}

func TestLockWaitWaitsForTheHolderAndGivesUpAfterTheTimeout(t *testing.T) {
	c, _ := newFakeEngine(t)
	ctx := context.Background()
	release, err := Lock(ctx, c, "proj", "egzo:test")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err := LockWait(ctx, c, "proj", "egzo:test", 400*time.Millisecond); err == nil || time.Since(started) < 350*time.Millisecond {
		t.Fatalf("a held lock was not waited for: err = %v after %s", err, time.Since(started))
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		if err := release(); err != nil {
			t.Errorf("release: %v", err)
		}
	}()
	got, err := LockWait(ctx, c, "proj", "egzo:test", 5*time.Second)
	if err != nil {
		t.Fatalf("the lock was not taken once released: %v", err)
	}
	if err := got(); err != nil {
		t.Errorf("release got: %v", err)
	}
}

func TestAnExpiredLeaseIsTakenOverAndItsHolderCannotRemoveTheNewOne(t *testing.T) {
	c, fake := newFakeEngine(t)
	ctx := context.Background()
	fake.names["proj.lock"], fake.containers["old"] = "old", map[string]string{
		engine.LabelLockHolder: "long gone", engine.LabelLockExpires: "1",
	}
	release, err := Lock(ctx, c, "proj", "egzo:test")
	if err != nil {
		t.Fatalf("an expired lease was not taken over: %v", err)
	}
	if fake.names["proj.lock"] == "old" {
		t.Fatal("the old lease is still the lock")
	}
	if err := release(); err != nil {
		t.Errorf("release: %v", err)
	}
	if fake.holds("proj.lock") {
		t.Error("the lease was not released")
	}
}

func TestALeaseAnotherCommandIsRemovingIsBusyNotAFailure(t *testing.T) {
	c, fake := newFakeEngine(t)
	ctx := context.Background()
	fake.names["proj.lock"], fake.containers["old"] = "old", map[string]string{
		engine.LabelLockHolder: "long gone", engine.LabelLockExpires: "1",
	}
	fake.deleteBusy = map[string]bool{"old": true}
	_, err := Lock(ctx, c, "proj", "egzo:test")
	var locked *LockedError
	if !asLocked(err, &locked) || !strings.Contains(err.Error(), "finishing") {
		t.Fatalf("an expired lease another taker is removing: %v", err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		fake.mu.Lock()
		delete(fake.containers, "old")
		delete(fake.names, "proj.lock")
		fake.mu.Unlock()
	}()
	release, err := LockWait(ctx, c, "proj", "egzo:test", 2*time.Second)
	if err != nil {
		t.Fatalf("a taker did not wait for the removal to finish: %v", err)
	}
	if err := release(); err != nil {
		t.Errorf("release: %v", err)
	}
}

func TestUnlockIgnoresALeaseAnotherCommandIsRemoving(t *testing.T) {
	c, fake := newFakeEngine(t)
	fake.names["proj.lock"], fake.containers["held"] = "held", map[string]string{
		engine.LabelLockHolder: "killed-1", engine.LabelLockExpires: strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10),
	}
	fake.deleteBusy = map[string]bool{"held": true}
	if holder, wasLocked, err := Unlock(context.Background(), c, "proj"); err != nil || !wasLocked || holder != "killed-1" {
		t.Errorf("holder = %q, locked = %v, err = %v", holder, wasLocked, err)
	}
}

func TestALeaseCreatedAfterTheCallerStoppedIsRemoved(t *testing.T) {
	c, fake := newFakeEngine(t)
	entered, proceed := make(chan struct{}), make(chan struct{})
	fake.createEntered, fake.createRelease = entered, proceed
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := Lock(ctx, c, "proj", "egzo:test")
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("the lease create did not start")
	}
	cancel()
	close(proceed)
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Lock error = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Lock did not return after the caller stopped")
	}
	if fake.holds("proj.lock") {
		t.Fatal("the lease created after the caller stopped is still held")
	}
}

func TestALiveLeaseNamesItsHolderAndItsAge(t *testing.T) {
	c, fake := newFakeEngine(t)
	fake.names["proj.lock"], fake.containers["held"] = "held", map[string]string{
		engine.LabelLockHolder: "egzo 0.3.0, pid 77 on elsewhere", engine.LabelLockExpires: strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10),
	}
	fake.created["held"] = time.Now().Add(-2 * time.Minute)
	_, err := Lock(context.Background(), c, "proj", "egzo:test")
	if err == nil || !strings.Contains(err.Error(), "pid 77 on elsewhere") || !strings.Contains(err.Error(), "held for 2m") {
		t.Errorf("err = %v, want the holder and its age", err)
	}
}

func deadpid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func leaseLabels(t *testing.T, holder string) map[string]string {
	t.Helper()
	labels := selfLockLabels()
	if labels == nil {
		t.Skip("the lock liveness labels need Linux's /proc")
	}
	out := map[string]string{}
	for key, value := range labels {
		out[key] = value
	}
	out[engine.LabelLockHolder] = holder
	out[engine.LabelLockExpires] = strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	return out
}

func TestAHolderOnThisHostWhosePidIsGoneIsTakenOverAtOnce(t *testing.T) {
	c, fake := newFakeEngine(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	pid := deadpid(t)
	labels := leaseLabels(t, fmt.Sprintf("egzo 0.3.0, pid %d on %s", pid, host))
	labels[engine.LabelLockPID] = strconv.Itoa(pid)
	labels[engine.LabelLockStart] = "1"
	fake.names["proj.lock"], fake.containers["dead"] = "dead", labels
	fake.created["dead"] = time.Now()
	release, err := Lock(context.Background(), c, "proj", "egzo:test")
	if err != nil {
		t.Fatalf("a lease of a killed process on this host was not taken over: %v", err)
	}
	if fake.names["proj.lock"] == "dead" {
		t.Fatal("the dead holder's lease is still the lock")
	}
	if err := release(); err != nil {
		t.Errorf("release: %v", err)
	}
}

func TestAHolderInTheSameNamespaceWithTheSameStartTimeIsAlive(t *testing.T) {
	c, fake := newFakeEngine(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	holder := fmt.Sprintf("egzo 0.3.0, pid %d on %s", os.Getpid(), host)
	labels := leaseLabels(t, holder)
	fake.names["proj.lock"], fake.containers["alive"] = "alive", labels
	fake.created["alive"] = time.Now()
	if _, err := Lock(context.Background(), c, "proj", "egzo:test"); err == nil || !strings.Contains(err.Error(), holder) {
		t.Fatalf("a live holder's lease was taken over: %v", err)
	}
}

func TestASameHostnameWithAnotherPIDNamespaceKeepsItsLease(t *testing.T) {
	c, fake := newFakeEngine(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	pid := deadpid(t)
	holder := fmt.Sprintf("egzo 0.3.0, pid %d on %s", pid, host)
	labels := leaseLabels(t, holder)
	labels[engine.LabelLockPID] = strconv.Itoa(pid)
	labels[engine.LabelLockPIDNS] = "/proc/another-pid-namespace/ns/pid"
	fake.names["proj.lock"], fake.containers["namespace"] = "namespace", labels
	fake.created["namespace"] = time.Now()
	if _, err := Lock(context.Background(), c, "proj", "egzo:test"); err == nil || !strings.Contains(err.Error(), holder) {
		t.Fatalf("a lease from another pid namespace was taken over: %v", err)
	}
}

func TestAHolderWhosePIDWasReusedByAProcessWithAnotherStartTimeIsTakenOver(t *testing.T) {
	c, fake := newFakeEngine(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	holder := fmt.Sprintf("egzo 0.3.0, pid %d on %s", os.Getpid(), host)
	labels := leaseLabels(t, holder)
	labels[engine.LabelLockPID] = strconv.Itoa(os.Getpid())
	labels[engine.LabelLockStart] = "9" + labels[engine.LabelLockStart]
	fake.names["proj.lock"], fake.containers["reused"] = "reused", labels
	fake.created["reused"] = time.Now()
	release, err := Lock(context.Background(), c, "proj", "egzo:test")
	if err != nil {
		t.Fatalf("a lease whose pid now names another process was not taken over: %v", err)
	}
	if fake.names["proj.lock"] == "reused" {
		t.Fatal("a reused pid's lease is still the lock")
	}
	if err := release(); err != nil {
		t.Errorf("release: %v", err)
	}
}

func TestAHolderOnAnotherHostKeepsItsLeaseEvenIfItsPidIsGoneHere(t *testing.T) {
	c, fake := newFakeEngine(t)
	holder := fmt.Sprintf("egzo 0.3.0, pid %d on elsewhere", deadpid(t))
	labels := leaseLabels(t, holder)
	labels[engine.LabelLockBootID] = "a-different-boot-id"
	fake.names["proj.lock"], fake.containers["remote"] = "remote", labels
	fake.created["remote"] = time.Now()
	if _, err := Lock(context.Background(), c, "proj", "egzo:test"); err == nil || !strings.Contains(err.Error(), holder) {
		t.Fatalf("a lease of another host was taken over: %v", err)
	}
}

func TestAHolderWithNoMachineReadableLabelsKeepsItsLease(t *testing.T) {
	c, fake := newFakeEngine(t)
	holder := fmt.Sprintf("egzo 0.3.0, pid %d on here", deadpid(t))
	fake.names["proj.lock"], fake.containers["remote"] = "remote", map[string]string{
		engine.LabelLockHolder: holder, engine.LabelLockExpires: strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10),
	}
	fake.created["remote"] = time.Now()
	if _, err := Lock(context.Background(), c, "proj", "egzo:test"); err == nil || !strings.Contains(err.Error(), holder) {
		t.Fatalf("a lease without machine-readable labels was taken over: %v", err)
	}
}

func TestUnlockRemovesTheLeaseWhoeverHoldsItAndSaysWho(t *testing.T) {
	c, fake := newFakeEngine(t)
	ctx := context.Background()
	if _, wasLocked, err := Unlock(ctx, c, "proj"); err != nil || wasLocked {
		t.Fatalf("nothing to unlock: %v %v", wasLocked, err)
	}
	fake.names["proj.lock"], fake.containers["held"] = "held", map[string]string{
		engine.LabelLockHolder: "killed-1", engine.LabelLockExpires: strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10),
	}
	holder, wasLocked, err := Unlock(ctx, c, "proj")
	if err != nil || !wasLocked || holder != "killed-1" || fake.holds("proj.lock") {
		t.Errorf("holder = %q, locked = %v, err = %v", holder, wasLocked, err)
	}
}

func TestATakerThatSawAnExpiredLeaseCannotRemoveTheOneAnotherTakerMadeSince(t *testing.T) {
	c, fake := newFakeEngine(t)
	ctx := context.Background()
	fake.names["proj.lock"], fake.containers["old"] = "old", map[string]string{engine.LabelLockHolder: "dead", engine.LabelLockExpires: "1"}
	// B read the expired lease (id "old") ...
	old, found, err := readLease(ctx, c, "proj")
	if err != nil || !found || old.id != "old" {
		t.Fatalf("read = %q %v %v", old.id, found, err)
	}
	oldID := old.id
	// ... then A took over ...
	release, err := Lock(ctx, c, "proj", "egzo:test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := release(); err != nil {
			t.Errorf("release: %v", err)
		}
	}()
	// ... and B removes what it read, which is gone: A's lease must stand.
	c.API.ContainerRemove(ctx, oldID, container.RemoveOptions{Force: true})
	if !fake.holds("proj.lock") {
		t.Fatal("removing the expired lease by its id took the live one")
	}
	if _, err := Lock(ctx, c, "proj", "egzo:test"); err == nil {
		t.Fatal("a second command took a lock that is held")
	}
}
