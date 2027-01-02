// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/seal"
	"github.com/egzo-ai/egzo/internal/stack"
)

// broken is a control stream that has ended.
type broken struct{}

func (broken) Read([]byte) (int, error)  { return 0, io.EOF }
func (broken) Write([]byte) (int, error) { return 0, errors.New("session shutdown") }

// notes is a control stream that takes what the link writes and never answers.
type notes struct{}

func (notes) Read([]byte) (int, error)    { select {} }
func (notes) Write(p []byte) (int, error) { return len(p), nil }

// heard is a control stream that collects what the link writes.
type heard struct{ said chan string }

func (h heard) Read([]byte) (int, error) { select {} }
func (h heard) Write(p []byte) (int, error) {
	h.said <- string(p)
	return len(p), nil
}

func TestUnlinkWaitsForAConnectionThatIsComingBack(t *testing.T) {
	l := New(Options{Project: "web", Hub: "https://hub"})
	l.control = hublink.NewLines(broken{})
	result := make(chan error, 1)
	go func() {
		state, err := l.Unlink(context.Background())
		if err == nil && state != hublink.StateUnlinked {
			err = errors.New("it ended " + state)
		}
		result <- err
	}()
	time.Sleep(20 * time.Millisecond) // the session is down: the write failed, and it waits

	stream := heard{said: make(chan string, 1)}
	l.mu.Lock()
	l.control = hublink.NewLines(stream)
	l.mu.Unlock()
	l.record(hublink.Verdict{State: hublink.StateApproved}) // a new connection's first verdict

	var message hublink.Unlink
	if err := json.Unmarshal([]byte(<-stream.said), &message); err != nil || !message.Unlink {
		t.Fatalf("the link said %+v, %v", message, err)
	}
	l.record(hublink.Verdict{State: hublink.StateUnlinked})
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestUnlinkOfAProjectTheHubTurnedAwayEndsAtOnce(t *testing.T) {
	for _, state := range []string{hublink.StateRevoked, hublink.StateUnregistered} {
		l := New(Options{Project: "web", Hub: "https://hub"})
		l.record(hublink.Verdict{State: state})
		began := time.Now()
		got, err := l.Unlink(context.Background())
		if err != nil || got != state || time.Since(began) > time.Second {
			t.Errorf("%s: %q, %v, after %v", state, got, err, time.Since(began))
		}
	}
}

func TestAnUnlinkThatTheHubRevokedOrWhoseAnswerWasLostEndsTooAndSaysWhich(t *testing.T) {
	for heard, want := range map[string]string{hublink.StateRevoked: hublink.StateRevoked, hublink.StateUnregistered: hublink.StateUnlinked} {
		l := New(Options{Project: "web", Hub: "https://hub"})
		l.record(hublink.Verdict{State: hublink.StateApproved})
		stream := notes{}
		l.mu.Lock()
		l.control = hublink.NewLines(stream)
		l.mu.Unlock()
		result := make(chan string, 1)
		go func() {
			state, _ := l.Unlink(context.Background())
			result <- state
		}()
		time.Sleep(10 * time.Millisecond)
		l.record(hublink.Verdict{State: heard})
		select {
		case got := <-result:
			if got != want {
				t.Errorf("after %s: %q", heard, got)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("after %s it kept waiting", heard)
		}
	}
}

func TestAnUnlinkNobodyAnswersGivesUp(t *testing.T) {
	unlinkAnswer = 20 * time.Millisecond
	defer func() { unlinkAnswer = 10 * time.Second }()
	l := New(Options{Project: "web", Hub: "https://hub"})
	l.record(hublink.Verdict{State: hublink.StateApproved})
	l.control = hublink.NewLines(notes{})
	if _, err := l.Unlink(context.Background()); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("err = %v", err)
	}
}

func TestRegisterOfALinkThatIsLockedOrRegisteredSendsNoCode(t *testing.T) {
	l := New(Options{Project: "web", Hub: "https://hub"})
	if _, err := l.Register(context.Background(), "egzo-link-x"); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Errorf("locked: %v", err)
	}
	l.record(hublink.Verdict{State: hublink.StateApproved})
	status, err := l.Register(context.Background(), "egzo-link-x")
	if err != nil || status.State != hublink.StateApproved || l.asked != nil {
		t.Errorf("registered: %+v, %v, asked %+v", status, err, l.asked)
	}
}

func TestACodeIsDroppedWhenTheHubDoesNotAnswer(t *testing.T) {
	registerWait = 20 * time.Millisecond
	defer func() { registerWait = dialLimit + 5*time.Second }()
	l := New(Options{Project: "web", Hub: "https://hub"})
	l.record(hublink.Verdict{State: hublink.StateUnregistered})
	if _, err := l.Register(context.Background(), "egzo-link-x"); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("err = %v", err)
	}
	if l.current() != nil {
		t.Error("the code is still held")
	}
	if strings.Contains(fmt.Sprintf("%+v", l.Status()), "egzo-link-x") {
		t.Error("the status shows the code")
	}
}

func TestUnlinkGivesUpOnAHubThatStaysAway(t *testing.T) {
	unlinkWait = 20 * time.Millisecond
	defer func() { unlinkWait = 5 * time.Second }()
	_, err := New(Options{Project: "web", Hub: "https://hub"}).Unlink(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("err = %v", err)
	}
}

func keysOf(t *testing.T, secret string) *seal.Keys {
	t.Helper()
	keys, err := seal.New([]byte(strings.Repeat(secret, 32)), "web")
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestTheKeyIsMadeOnceSealedAndComesBack(t *testing.T) {
	dir := t.TempDir()
	first, err := loadKey(dir, keysOf(t, "a"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := loadKey(dir, keysOf(t, "a"))
	if err != nil || !first.Equal(second) {
		t.Fatalf("the key changed: %v", err)
	}
	stored, _ := os.ReadFile(filepath.Join(dir, keyFile))
	if bytes.Contains(stored, first.Seed()) {
		t.Error("the key is on the volume in clear")
	}
}

func TestAKeySealedWithAnotherSecretKeyIsRefusedAndKept(t *testing.T) {
	dir := t.TempDir()
	if _, err := loadKey(dir, keysOf(t, "a")); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, keyFile))
	if _, err := loadKey(dir, keysOf(t, "b")); err == nil || !strings.Contains(err.Error(), "another secret key") {
		t.Fatalf("err = %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, keyFile))
	if !bytes.Equal(before, after) {
		t.Error("a wrong key changed the volume")
	}
}

func TestRekeyMovesTheKeyToTheNewSecretKey(t *testing.T) {
	dir := t.TempDir()
	secret := func(c string) []byte { return []byte(strings.Repeat(c, 32)) }
	l := New(Options{Project: "web", Hub: "https://hub", Dir: dir, Engine: &Engine{}})
	if err := l.Unlock(secret("a"), ""); err != nil {
		t.Fatal(err)
	}
	if err := l.Rekey(secret("b")); err != nil {
		t.Fatal(err)
	}
	moved, err := loadKey(dir, keysOf(t, "b"))
	if err != nil || !moved.Equal(l.key) {
		t.Fatalf("the key did not move: %v", err)
	}
	if _, err := loadKey(dir, keysOf(t, "a")); !strings.Contains(fmt.Sprint(err), "another secret key") {
		t.Errorf("the old secret key still opens it: %v", err)
	}
}

func TestALinkThatRestartedCannotRekey(t *testing.T) {
	if err := New(Options{Project: "web", Hub: "https://hub", Dir: t.TempDir()}).Rekey([]byte(strings.Repeat("b", 32))); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("err = %v", err)
	}
}

func TestTheWrongSecretKeyDoesNotLockALinkThatHoldsItsKey(t *testing.T) {
	dir := t.TempDir()
	l := New(Options{Project: "web", Hub: "https://hub", Dir: dir, Engine: &Engine{}})
	if err := l.Unlock([]byte(strings.Repeat("a", 32)), ""); err != nil {
		t.Fatal(err)
	}
	l.record(hublink.Verdict{State: hublink.StateApproved})
	if err := l.Unlock([]byte(strings.Repeat("b", 32)), ""); err == nil {
		t.Fatal("the wrong key was taken")
	}
	if got := l.Status().State; got != hublink.StateApproved {
		t.Errorf("state = %s", got)
	}
}

func TestALogFullOfEscapesFitsAReply(t *testing.T) {
	log := strings.Repeat("\x1b[31m<first>\n", 1<<18) + "the end\n"
	got := tailThatFits(log)
	encoded, _ := json.Marshal(got)
	if len(encoded) > maxResult {
		t.Fatalf("%d bytes as JSON", len(encoded))
	}
	if len(got) == 0 || !strings.HasSuffix(got, "the end\n") || !strings.HasPrefix(got, "\x1b[31m") {
		t.Errorf("kept %d bytes, starting %q", len(got), got[:min(len(got), 10)])
	}
	if short := "a short log\n"; tailThatFits(short) != short {
		t.Error("a log that fits changed")
	}
}

func TestAResultTooLongForALineIsSaid(t *testing.T) {
	if result, failure := encodeResult("spec", []byte(strings.Repeat("x", maxResult))); result != nil || !strings.Contains(failure, "spec") {
		t.Errorf("%d bytes, %q", len(result), failure)
	}
	result, failure := encodeResult("spec", []byte(strings.Repeat("x", maxResult/2)))
	if failure != "" {
		t.Fatal(failure)
	}
	var out bytes.Buffer
	lines := hublink.NewLines(&out)
	if err := lines.Write(hublink.Reply{Done: true, Result: result}); err != nil {
		t.Fatal(err)
	}
	var reply hublink.Reply
	if err := lines.Read(&reply); err != nil {
		t.Errorf("the hub would refuse it: %v", err)
	}
}

// sessions is the two ends of a connection: the hub's and the link's.
func sessions(t *testing.T) (hub, link *yamux.Session) {
	t.Helper()
	a, b := net.Pipe()
	config := yamux.DefaultConfig()
	config.LogOutput = io.Discard
	hub, err := yamux.Server(a, config)
	if err != nil {
		t.Fatal(err)
	}
	link, err = yamux.Client(b, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close(); link.Close() })
	return hub, link
}

// ask opens a stream and sends a verb.
func ask(t *testing.T, hub *yamux.Session, verb string) (*yamux.Stream, *hublink.Lines) {
	t.Helper()
	stream, err := hub.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	lines := hublink.NewLines(stream)
	if err := lines.Write(hublink.Request{Verb: verb}); err != nil {
		t.Fatal(err)
	}
	return stream, lines
}

func TestALockTakingVerbStopsWhenTheHubClosesItsStream(t *testing.T) {
	hub, link := net.Pipe()
	watched, stop := watchHubClose(context.Background(), link)
	_ = hub.Close()
	select {
	case <-watched.Done():
	case <-time.After(time.Second):
		t.Fatal("the verb kept running after the hub closed its stream")
	}
	stop()
	_ = link.Close()
}

func TestALockTakingVerbStopsWhenItEndsAndLeavesItsStreamAlone(t *testing.T) {
	hub, link := net.Pipe()
	defer hub.Close()
	defer link.Close()
	watched, stop := watchHubClose(context.Background(), link)
	done := make(chan struct{})
	go func() {
		stop()
		close(done)
	}()
	select {
	case <-done:
		if watched.Err() == nil {
			t.Error("stopping the watch did not end the verb")
		}
	case <-time.After(time.Second):
		t.Fatal("stopping the watch waited on the hub")
	}
}

func TestALockTakingVerbStopsWhenTheHubClosesItsStreamInAnswer(t *testing.T) {
	hub, session := sessions(t)
	serving, cancel := context.WithCancel(context.Background())
	defer cancel()
	var approval atomic.Pointer[context.Context]
	approval.Store(&serving)
	entered := make(chan struct{})
	ended := make(chan error, 1)
	engine := &Engine{spawnCall: func(ctx context.Context, _ string, _ hublink.SpawnRequest, _ func(string)) (string, error) {
		close(entered)
		<-ctx.Done()
		ended <- ctx.Err()
		return "", ctx.Err()
	}}
	go New(Options{Project: "web", Hub: "https://hub", Engine: engine}).serve(serving, session, &approval)
	stream, _ := ask(t, hub, hublink.VerbSpawn)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the spawn did not run")
	}
	_ = stream.Close()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the spawn's context ended with %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the spawn kept running after the hub closed its stream")
	}
}

func TestOnlyLockTakingVerbsWatchTheHubStreamClose(t *testing.T) {
	for _, verb := range []string{hublink.VerbSpawn, hublink.VerbRemove, hublink.VerbPrune} {
		if !lockTaker(verb) {
			t.Errorf("%s should watch the stream close", verb)
		}
	}
	for _, verb := range []string{hublink.VerbProject, hublink.VerbAttach, hublink.VerbForward, hublink.VerbFiles, hublink.VerbAHP, hublink.VerbEvents} {
		if lockTaker(verb) {
			t.Errorf("%s should not read from the stream", verb)
		}
	}
}

func TestAVerbThatCameWithoutAnApprovalNeverRuns(t *testing.T) {
	hub, session := sessions(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var approval atomic.Pointer[context.Context]
	go New(Options{Project: "web", Hub: "https://hub"}).serve(ctx, session, &approval)

	stale, staleLines := ask(t, hub, "stale")
	stale.SetDeadline(time.Now().Add(100 * time.Millisecond))
	var reply hublink.Reply
	if err := staleLines.Read(&reply); !errors.Is(err, yamux.ErrTimeout) {
		t.Fatalf("a project that is not approved said %+v, %v", reply, err)
	}

	approval.Store(&ctx)
	stale.SetDeadline(time.Now().Add(100 * time.Millisecond))
	if err := staleLines.Read(&reply); !errors.Is(err, yamux.ErrTimeout) {
		t.Fatalf("the verb from before the approval ran: %+v, %v", reply, err)
	}
	stream, lines := ask(t, hub, "fresh")
	stream.SetDeadline(time.Now().Add(5 * time.Second))
	if err := lines.Read(&reply); err != nil || !strings.Contains(reply.Error, `no verb "fresh"`) {
		t.Fatalf("an approved project said %+v, %v", reply, err)
	}
}

func TestAStreamLeftWithoutAnApprovalIsClosed(t *testing.T) {
	ignoreFor = 20 * time.Millisecond
	defer func() { ignoreFor = time.Minute }()
	hub, session := sessions(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var approval atomic.Pointer[context.Context]
	go New(Options{Project: "web", Hub: "https://hub"}).serve(ctx, session, &approval)
	stream, lines := ask(t, hub, "project")
	stream.SetDeadline(time.Now().Add(5 * time.Second))
	var reply hublink.Reply
	if err := lines.Read(&reply); !errors.Is(err, io.EOF) {
		t.Errorf("got %+v, %v", reply, err)
	}
}

func TestALinkRefusesAHubOfAProtocolItDoesNotSpeakByTheHubsRule(t *testing.T) {
	l := New(Options{Project: "web", Hub: "https://hub"})
	if got := l.refusal(hublink.Greeting{Protocol: hublink.Version}); got != "" {
		t.Errorf("a hub of this protocol: %q", got)
	}
	want := fmt.Sprintf("the hub speaks protocol %d and this link speaks %d: upgrade the project (a newer egzo, then `egzo project up`)", hublink.Version+1, hublink.Version)
	if got := l.refusal(hublink.Greeting{Protocol: hublink.Version + 1}); got != want {
		t.Errorf("a hub of the next protocol: %q", got)
	}
	if got := l.refusal(hublink.Greeting{Protocol: 0}); !strings.Contains(got, "upgrade the hub") {
		t.Errorf("a hub of no version: %q", got)
	}
	if got := l.refusal(hublink.Greeting{Protocol: hublink.Version + 2, Refused: "this hub speaks protocol 3"}); got != "this hub speaks protocol 3" {
		t.Errorf("what a hub that refused said is what the link says: %q", got)
	}
}

func TestTheHubsReleaseComesWithAnApprovalAndCannotDriveATerminal(t *testing.T) {
	l := New(Options{Project: "web", Hub: "https://hub"})
	l.record(hublink.Verdict{State: hublink.StateApproved, Project: "p-1", Owner: "alice", Release: "1.2.3\x1b[2J" + strings.Repeat("x", 200)})
	status := l.Status()
	if !strings.HasPrefix(status.HubRelease, "1.2.3") || strings.Contains(status.HubRelease, "\x1b") || len([]rune(status.HubRelease)) > maxRelease {
		t.Errorf("release %q", status.HubRelease)
	}
	l.setState(hublink.StateUnreachable, "gone")
	if l.Status().HubRelease != status.HubRelease {
		t.Errorf("a hub away keeps what it said: %+v", l.Status())
	}
	l.incompatible("this hub speaks protocol 3 and the link speaks 1: upgrade the project")
	if got := l.Status(); got.HubRelease != "" || got.Text() != "incompatible with https://hub: this hub speaks protocol 3 and the link speaks 1: upgrade the project" {
		t.Errorf("status %+v says %q", got, got.Text())
	}
	l.record(hublink.Verdict{State: hublink.StateRevoked, Release: "1.2.3"})
	if got := l.Status().HubRelease; got != "" {
		t.Errorf("a verdict that does not approve says no release: %q", got)
	}
}

func TestUnlinkOfAnIncompatibleLinkSaysWhyAtOnce(t *testing.T) {
	defer func(wait time.Duration) { unlinkWait = wait }(unlinkWait)
	unlinkWait = time.Minute
	l := New(Options{Project: "web", Hub: "https://hub"})
	l.incompatible("upgrade the hub")
	began := time.Now()
	if _, err := l.Unlink(context.Background()); err == nil || !strings.Contains(err.Error(), "upgrade the hub") || time.Since(began) > time.Second {
		t.Errorf("err %v after %v", err, time.Since(began))
	}
}

func TestTheLinkUsesWhatTheHubHasAndSaysWhatItLacks(t *testing.T) {
	l := New(Options{Project: "web", Hub: "https://hub", FeaturesOff: []string{hublink.FeatureFiles}})
	offers := l.offers()
	if slices.Contains(offers, hublink.FeatureFiles) || !slices.Contains(offers, hublink.FeatureCore) {
		t.Errorf("offers %q", offers)
	}
	withoutMessages := New(Options{Project: "web", Hub: "https://hub", FeaturesOff: []string{hublink.FeatureMessages}}).offers()
	if slices.Contains(withoutMessages, hublink.FeatureMessages) {
		t.Errorf("turning messages off left messages on: %q", withoutMessages)
	}
	approved := hublink.Verdict{State: hublink.StateApproved, Features: []string{hublink.FeatureCore, hublink.FeatureMessages, "newer"}}
	if got := inUse(approved, offers); !slices.Equal(got, []string{hublink.FeatureCore, hublink.FeatureMessages}) {
		t.Errorf("in use %q", got)
	}
	lacks := hubLacks(approved, offers)
	if slices.Contains(lacks, "newer") || !slices.Contains(lacks, hublink.FeatureTerminal) || slices.Contains(lacks, hublink.FeatureFiles) {
		t.Errorf("the hub lacks %q: not files, which the project turned off", lacks)
	}
	if hubLacks(hublink.Verdict{State: hublink.StateRevoked}, offers) != nil {
		t.Error("a verdict that does not approve says nothing of features")
	}
}

func TestAFeatureTheProjectTurnedOffIsRefusedWhateverTheHubAsks(t *testing.T) {
	hub, session := sessions(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var approval atomic.Pointer[context.Context]
	approval.Store(&ctx)
	go New(Options{Project: "web", Hub: "https://hub", FeaturesOff: []string{hublink.FeatureFiles}}).serve(ctx, session, &approval)
	stream, lines := ask(t, hub, hublink.VerbWorkspaces)
	stream.SetDeadline(time.Now().Add(5 * time.Second))
	var reply hublink.Reply
	if err := lines.Read(&reply); err != nil || !reply.Done || !strings.Contains(reply.Error, "files is turned off by this project") {
		t.Fatalf("workspaces said %+v, %v", reply, err)
	}
}

func TestAPreviewAddressIsHandedOnOnlyWhenPreviewsAreInUse(t *testing.T) {
	v := hublink.Verdict{State: hublink.StateApproved, Features: hublink.Features, Preview: "https://%s.example.net/"}
	if got := previewOf(v, New(Options{}).offers()); got != v.Preview {
		t.Errorf("in use: %q", got)
	}
	if got := previewOf(v, New(Options{FeaturesOff: []string{hublink.FeaturePreviews}}).offers()); got != "" {
		t.Errorf("a project that turned previews off is handed %q", got)
	}
	v.Features = []string{hublink.FeatureCore}
	if got := previewOf(v, New(Options{}).offers()); got != "" {
		t.Errorf("a hub without previews, which sends an address anyway: %q", got)
	}
}

func TestAProjectWithoutAHPSaysNoTemplateHasIt(t *testing.T) {
	published := Published{Templates: map[string]string{"oc": "h"}, AHP: map[string]hublink.AHPMode{"oc": {Terminal: true}}}
	if got := New(Options{}).withoutAHP(published); got.AHP == nil {
		t.Error("ahp-preview is offered")
	}
	if got := New(Options{FeaturesOff: []string{hublink.FeatureAHPPreview}}).withoutAHP(published); got.AHP != nil || got.Templates == nil {
		t.Errorf("turned off: %+v", got)
	}
}

func TestTurningMessagesOffRefusesArchiveToo(t *testing.T) {
	hub, session := sessions(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var approval atomic.Pointer[context.Context]
	approval.Store(&ctx)
	go New(Options{Project: "web", Hub: "https://hub", FeaturesOff: []string{hublink.FeatureMessages}}).serve(ctx, session, &approval)
	stream, lines := ask(t, hub, hublink.VerbArchive)
	stream.SetDeadline(time.Now().Add(5 * time.Second))
	var reply hublink.Reply
	if err := lines.Read(&reply); err != nil || !reply.Done || !strings.Contains(reply.Error, "messages is turned off by this project") {
		t.Fatalf("archive said %+v, %v", reply, err)
	}
}

func TestArchiveTreatsAGoneMessageAsDoneButNotAnOlderSidecar(t *testing.T) {
	if !archiveDone(&stack.SidecarError{Status: 404, Message: "POST /v1/messages/m1/archive: 404 no such message"}) {
		t.Error("a message control no longer has is done")
	}
	if archiveDone(&stack.SidecarError{Status: 404, Message: "POST /v1/messages/m1/archive: 404 page not found"}) {
		t.Error("an older sidecar without the route is not done")
	}
	if !archiveDone(&stack.SidecarError{Status: 400, Message: "POST /v1/messages/m1/archive: 400 message m1 is addressed to user:7: only it can archive it"}) {
		t.Error("a message not addressed to that actor is done")
	}
	if archiveDone(&stack.SidecarError{Status: 400, Message: "POST /v1/messages/m1/archive: 400 invalid actor"}) {
		t.Error("an invalid actor is not done")
	}
	if archiveDone(errors.New("control sidecar: no such message")) {
		t.Error("a plain error is not done")
	}
}
