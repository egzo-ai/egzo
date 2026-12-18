// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

const address = "https://hub.example.org"

// pair is a session over a pipe, the link's side first.
func pair(t *testing.T) (*yamux.Session, *yamux.Session) {
	t.Helper()
	a, b := net.Pipe()
	link, err := yamux.Client(a, yamuxConfig())
	if err != nil {
		t.Fatal(err)
	}
	hub, err := yamux.Server(b, yamuxConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { link.Close(); hub.Close() })
	return link, hub
}

type handshake struct {
	protocol int
	hub      string // the address the link signs
	key      ed25519.PrivateKey
	code     string             // the code it presents
	signed   *string            // the code it signs, when it is not the one it presents
	signer   ed25519.PrivateKey // who signs, when it is not the key it says it is
	// prove is a link that proves its key after the hub refused it, as this egzo's link does; without it, it hangs up, as an older one does
	prove    bool
	refuse   string   // the link refusing the hub, in its proof
	greeter  *Greeter // the hub, when it is not this egzo's at address
	features []string // what the link says it has, when it is not this egzo's
}

// run plays the link's side of a handshake against the hub's, and returns the hub's result and the greeting the link got.
func (h handshake) run(t *testing.T) (*Peer, Greeting, error) {
	t.Helper()
	link, hub := pair(t)
	done := make(chan Greeting, 1)
	go func() {
		stream, err := link.OpenStream()
		if err != nil {
			t.Error(err)
			return
		}
		lines := NewLines(stream)
		public := h.key.Public().(ed25519.PublicKey)
		features := h.features
		if features == nil {
			features = Features
		}
		_ = lines.Write(Hello{Protocol: h.protocol, Project: "web", Key: public, Features: features})
		var greeting Greeting
		_ = lines.Read(&greeting)
		if greeting.Refused != "" && !h.prove {
			stream.Close()
		} else {
			signed, signer := h.code, h.key
			if h.signed != nil {
				signed = *h.signed
			}
			if h.signer != nil {
				signer = h.signer
			}
			_ = lines.Write(Proof{Signature: ed25519.Sign(signer, Signed(h.hub, greeting.Nonce, public, signed)), Code: h.code, Refused: h.refuse})
		}
		done <- greeting
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	greeter := Greeter{Hub: address}
	if h.greeter != nil {
		greeter = *h.greeter
	}
	peer, err := greeter.Handshake(ctx, hub)
	return peer, <-done, err
}

func newKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestAKeyThatSignsTheChallengeIsLetIn(t *testing.T) {
	peer, greeting, err := handshake{protocol: Version, hub: address, key: newKey(t)}.run(t)
	if err != nil || peer == nil || peer.Hello.Project != "web" || len(greeting.Nonce) != 32 || peer.Code != "" {
		t.Fatalf("peer %+v, greeting %+v, err %v", peer, greeting, err)
	}
	if peer.control.limit != maxControl {
		t.Errorf("a link that proved its key may send %d bytes on its control stream", peer.control.limit)
	}
}

func TestACodeComesWithTheProofAndIsCoveredByIt(t *testing.T) {
	peer, _, err := handshake{protocol: Version, hub: address, key: newKey(t), code: "egzo-link-abc"}.run(t)
	if err != nil || peer.Code != "egzo-link-abc" {
		t.Fatalf("peer %+v, err %v", peer, err)
	}
	other := "egzo-link-another"
	if _, _, err := (handshake{protocol: Version, hub: address, key: newKey(t), code: "egzo-link-abc", signed: &other}).run(t); err == nil {
		t.Error("a code that was not signed was taken")
	}
	nothing := ""
	if _, _, err := (handshake{protocol: Version, hub: address, key: newKey(t), code: "egzo-link-abc", signed: &nothing}).run(t); err == nil {
		t.Error("a code was added to a proof made without one")
	}
}

func TestACodeSignedForOneKeyIsNoUseToAnother(t *testing.T) {
	if _, _, err := (handshake{protocol: Version, hub: address, key: newKey(t), code: "egzo-link-abc", signer: newKey(t)}).run(t); err == nil {
		t.Fatal("a proof of one key was taken for another")
	}
}

func TestWhatIsSignedTellsTheHubFromTheCode(t *testing.T) {
	nonce, key := []byte("nonce"), make(ed25519.PublicKey, ed25519.PublicKeySize)
	if bytes.Equal(Signed("https://hub", nonce, key, "0\ncode"), Signed("https://hub\n0\ncode", nonce, key, "")) {
		t.Error("two different things are signed the same")
	}
}

func TestAHelloOfAnyLengthIsNotReadByAStranger(t *testing.T) {
	link, hub := pair(t)
	go func() {
		stream, err := link.OpenStream()
		if err != nil {
			return
		}
		_, _ = stream.Write(bytes.Repeat([]byte("x"), 2*maxHello))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Handshake(ctx, hub, address); err == nil || !strings.Contains(err.Error(), "refusing the stream") {
		t.Fatalf("err = %v", err)
	}
}

func TestAStrangerWhoSaysNothingGetsTheTimeItWasGiven(t *testing.T) {
	link, hub := pair(t)
	go func() { _, _ = link.OpenStream() }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	began := time.Now()
	if _, err := Handshake(ctx, hub, address); err == nil {
		t.Fatal("a link that said nothing was taken")
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("it held its slot for %v", took)
	}
}

// silence is a control stream that stays open and says nothing, as a link's does.
type silence struct{}

func (silence) Read([]byte) (int, error)    { select {} }
func (silence) Write(p []byte) (int, error) { return len(p), nil }

// proved is a hub's Peer of a connection, past the handshake, with the link's end of its control stream.
func proved(t *testing.T) (*Peer, *yamux.Session, *Lines) {
	t.Helper()
	link, hub := pair(t)
	stream, err := link.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	lines := NewLines(stream)
	public := newKey(t).Public().(ed25519.PublicKey)
	if err := lines.Write(Hello{Protocol: Version}); err != nil { // yamux tells the hub of a stream with its first bytes
		t.Fatal(err)
	}
	accepted, err := hub.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	control := NewLines(accepted)
	var hello Hello
	if err := control.Read(&hello); err != nil {
		t.Fatal(err)
	}
	control.limit = maxControl
	return &Peer{Hello: Hello{Key: public}, features: Features, session: hub, control: control}, link, lines
}

func TestALineOverTheControlLimitEndsTheConnection(t *testing.T) {
	peer, _, lines := proved(t)
	go peer.Run(context.Background(), Handlers{})
	if err := lines.Write(Unlink{}); err != nil {
		t.Fatal(err)
	}
	go lines.Write(FeedOpen{Feed: strings.Repeat("x", 2*maxControl)})
	select {
	case <-peer.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the connection stayed up")
	}
}

func TestControlMessagesAreHeldBack(t *testing.T) {
	controlPause = 30 * time.Millisecond
	defer func() { controlPause = 100 * time.Millisecond }()
	peer, _, lines := proved(t)
	asked := make(chan time.Time, 1)
	go peer.Run(context.Background(), Handlers{Unlink: func() Verdict {
		asked <- time.Now()
		return Verdict{State: StateUnlinked}
	}})
	began := time.Now()
	for range 10 {
		if err := lines.Write(Unlink{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := lines.Write(Unlink{Unlink: true}); err != nil {
		t.Fatal(err)
	}
	if took := (<-asked).Sub(began); took < 10*controlPause {
		t.Errorf("11 messages were read in %v", took)
	}
}

func TestTheAnswerToAnUnlinkArrivesAndThenTheConnectionEnds(t *testing.T) {
	peer, _, lines := proved(t)
	asked := make(chan struct{}, 1)
	go peer.Run(context.Background(), Handlers{Unlink: func() Verdict {
		asked <- struct{}{}
		return Verdict{State: StateUnlinked}
	}})
	if err := lines.Write(Unlink{Unlink: true}); err != nil {
		t.Fatal(err)
	}
	<-asked
	var verdict Verdict
	if err := lines.Read(&verdict); err != nil || verdict.State != StateUnlinked {
		t.Fatalf("the link heard %+v, %v", verdict, err)
	}
	select {
	case <-peer.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the connection stayed up")
	}
}

func TestALinkThatDoesNotHangUpIsClosed(t *testing.T) {
	peer, _, _ := proved(t)
	began := time.Now()
	if err := peer.Finish(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took < finishGrace {
		t.Errorf("it was closed after %v, with no time to hear its verdict", took)
	}
	select {
	case <-peer.Closed():
	default:
		t.Error("the connection stayed up")
	}

	peer, link, _ := proved(t)
	done := make(chan struct{})
	go func() { _ = peer.Finish(); close(done) }()
	link.Close()
	<-done
}

func TestAFeedIsPacedInBytesBeforeItIsDecoded(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: Features, session: hub, control: NewLines(silence{})}
	var paced atomic.Int64
	decoded := make(chan int64, 1)
	go peer.Run(context.Background(), Handlers{
		Status: func(StatusLine) {
			select {
			case decoded <- paced.Load():
			default:
			}
		},
		Pace: func(n int) { paced.Add(int64(n)) },
	})
	stream, err := link.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	lines := NewLines(stream)
	if err := lines.Write(FeedOpen{Feed: FeedStatus}); err != nil {
		t.Fatal(err)
	}
	var start FeedStart
	if err := lines.Read(&start); err != nil {
		t.Fatal(err)
	}
	line := StatusLine{Reason: strings.Repeat("x", 2<<20)}
	if err := lines.Write(line); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-decoded:
		if got < 2<<20 {
			t.Errorf("%d bytes were paced before a line of 2 MiB was decoded", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the line never came")
	}
}

func TestASignatureForAnotherHubIsRefused(t *testing.T) {
	if _, _, err := (handshake{protocol: Version, hub: "https://evil.example.org", key: newKey(t)}).run(t); err == nil {
		t.Fatal("a proof made for another hub was accepted: a hub could log in elsewhere as its links")
	}
}

func TestAVersionTwoApartIsToldWhichSideToUpgrade(t *testing.T) {
	_, greeting, err := handshake{protocol: Version + 2, hub: address, key: newKey(t)}.run(t)
	if err == nil || !strings.Contains(greeting.Refused, "upgrade the hub") {
		t.Errorf("a link two versions newer: greeting %+v, err %v", greeting, err)
	}
	newer := &Greeter{Hub: address, Protocol: Version + 2}
	_, greeting, err = handshake{protocol: Version, hub: address, key: newKey(t), greeter: newer}.run(t)
	if err == nil || !strings.Contains(greeting.Refused, "upgrade the project") {
		t.Errorf("a hub two versions newer: greeting %+v, err %v", greeting, err)
	}
}

// The protocol version is the frame of the handshake: another one, older or newer, is refused, and which side to upgrade is said.
func TestAnotherVersionIsRefusedEitherWay(t *testing.T) {
	for _, c := range []struct{ hub, link int }{{Version + 1, Version}, {Version, Version + 1}} {
		_, greeting, err := handshake{protocol: c.link, hub: address, key: newKey(t), greeter: &Greeter{Hub: address, Protocol: c.hub}}.run(t)
		var refusal *Refusal
		if !errors.As(err, &refusal) || greeting.Refused == "" {
			t.Errorf("hub %d, link %d: greeting %+v, err %v", c.hub, c.link, greeting, err)
		}
	}
	if Supported(0) || Supported(Version+1) || !Supported(Version) {
		t.Error("this egzo speaks Version and no other")
	}
}

// Which releases talk is which have a version of core in common: a hub that keeps the core of older links takes them, one that dropped it
// refuses them and says which side to upgrade.
func TestALinkWithACoreInCommonIsTakenAndOneWithoutIsRefused(t *testing.T) {
	both := &Greeter{Hub: address, Features: []string{"core", "core_v2", "files"}}
	peer, greeting, err := handshake{protocol: Version, hub: address, key: newKey(t), greeter: both, features: []string{"core", "files"}}.run(t)
	if err != nil || greeting.Refused != "" || FeatureVersion(peer.Features(), FeatureCore) != 1 || len(peer.FeaturesOff()) != 0 {
		t.Fatalf("peer %+v, greeting %+v, err %v", peer, greeting, err)
	}
	newer := &Greeter{Hub: address, Features: []string{"core_v2", "files"}}
	_, greeting, err = handshake{protocol: Version, hub: address, key: newKey(t), greeter: newer, features: []string{"core", "files"}}.run(t)
	var refusal *Refusal
	if !errors.As(err, &refusal) || !strings.Contains(greeting.Refused, "no core in common") || !strings.Contains(greeting.Refused, "upgrade the project") {
		t.Errorf("a hub with core_v2 only: greeting %+v, err %v", greeting, err)
	}
	_, greeting, _ = handshake{protocol: Version, hub: address, key: newKey(t), greeter: both, features: []string{"core_v3"}}.run(t)
	if !strings.Contains(greeting.Refused, "upgrade the hub") {
		t.Errorf("a link with a core newer than the hub's: greeting %+v", greeting)
	}
	_, greeting, _ = handshake{protocol: Version, hub: address, key: newKey(t), features: []string{}}.run(t)
	if !strings.Contains(greeting.Refused, "no core") {
		t.Errorf("a link that says no feature: greeting %+v", greeting)
	}
}

// greetingLine is the line a hub greets whoever sends this Hello with, as it is on the wire.
func greetingLine(t *testing.T, hello Hello) map[string]json.RawMessage {
	t.Helper()
	link, hub := pair(t)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = Handshake(ctx, hub, address)
	}()
	stream, err := link.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	lines := NewLines(stream)
	if err := lines.Write(hello); err != nil {
		t.Fatal(err)
	}
	var line map[string]json.RawMessage
	if err := lines.Read(&line); err != nil {
		t.Fatal(err)
	}
	return line
}

func TestAStrangerLearnsTheHubsProtocolAndNotItsRelease(t *testing.T) {
	public := newKey(t).Public().(ed25519.PublicKey)
	for _, protocol := range []int{Version, Version + 2} {
		line := greetingLine(t, Hello{Protocol: protocol, Project: "web", Key: public})
		for field := range line {
			if field != "Protocol" && field != "Nonce" && field != "Refused" {
				t.Errorf("protocol %d: the greeting says %s: %s", protocol, field, line[field])
			}
		}
		if string(line["Protocol"]) != fmt.Sprint(Version) {
			t.Errorf("protocol %d: greeting %v", protocol, line)
		}
	}
}

func TestARefusedLinkThatProvesItsKeyIsKnownToTheHub(t *testing.T) {
	key := newKey(t)
	_, greeting, err := handshake{protocol: Version + 2, hub: address, key: key, prove: true}.run(t)
	var refusal *Refusal
	if !errors.As(err, &refusal) || !refusal.Proved || refusal.ByLink || !bytes.Equal(refusal.Hello.Key, key.Public().(ed25519.PublicKey)) {
		t.Fatalf("err %v (%+v)", err, refusal)
	}
	if len(greeting.Nonce) != 32 || refusal.Reason != greeting.Refused {
		t.Errorf("the hub challenges a link it refuses, and says why: %+v", greeting)
	}
}

func TestARefusedLinkThatHangsUpIsRefusedAtOnceAndProvesNothing(t *testing.T) {
	began := time.Now()
	_, _, err := handshake{protocol: Version + 2, hub: address, key: newKey(t)}.run(t)
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Proved {
		t.Fatalf("err %v (%+v)", err, refusal)
	}
	if time.Since(began) > 2*time.Second {
		t.Errorf("a link of an older egzo hangs up at the refusal, and is not waited for: %v", time.Since(began))
	}
	if _, _, err := (handshake{protocol: Version + 2, hub: address, key: newKey(t), prove: true, signer: newKey(t)}).run(t); !errors.As(err, &refusal) || refusal.Proved {
		t.Errorf("a proof that does not verify proves nothing: %v (%+v)", err, refusal)
	}
}

func TestALinkThatRefusesTheHubSaysWhyInItsProof(t *testing.T) {
	_, _, err := handshake{protocol: Version, hub: address, key: newKey(t), refuse: "upgrade the hub"}.run(t)
	var refusal *Refusal
	if !errors.As(err, &refusal) || !refusal.ByLink || !refusal.Proved || refusal.Reason != "upgrade the hub" {
		t.Fatalf("err %v (%+v)", err, refusal)
	}
	if _, _, err := (handshake{protocol: Version, hub: address, key: newKey(t), refuse: "upgrade", signer: newKey(t)}).run(t); errors.As(err, &refusal) {
		t.Errorf("a refusal whose proof does not verify is no project's: %+v", refusal)
	}
}

func TestAHubTakesTheVersionsItSupports(t *testing.T) {
	lenient := &Greeter{Hub: address, Protocol: Version + 3, Supports: func(int) bool { return true }}
	peer, greeting, err := handshake{protocol: Version, hub: address, key: newKey(t), greeter: lenient}.run(t)
	if err != nil || peer == nil || greeting.Protocol != Version+3 {
		t.Fatalf("peer %v, greeting %+v, err %v", peer, greeting, err)
	}
}

func TestBothSidesSayWhichSideToUpgradeByOneRule(t *testing.T) {
	if got := HubRefuses(Version, Version+2); !strings.Contains(got, "upgrade the hub") {
		t.Errorf("a hub older than its link: %q", got)
	}
	if got := LinkRefuses(Version + 2); !strings.Contains(got, fmt.Sprintf("protocol %d and this link speaks %d", Version+2, Version)) || !strings.Contains(got, "upgrade the project") {
		t.Errorf("a link older than its hub: %q", got)
	}
	if got := LinkRefuses(Version - 1); !strings.Contains(got, "upgrade the hub") {
		t.Errorf("a hub older than its link: %q", got)
	}
}

func TestTheStatusSaysWhatTheHubRuns(t *testing.T) {
	approved := Status{State: StateApproved, Hub: "https://hub", Project: "p-1", Owner: "alice", HubRelease: "1.2.3"}
	if got := approved.Text(); got != "linked to https://hub (egzo 1.2.3) as p-1, owned by alice" {
		t.Errorf("approved: %q", got)
	}
	refused := Status{State: StateIncompatible, Hub: "https://hub", Error: "the hub speaks protocol 2 and this link speaks 1: upgrade the project"}
	if got := refused.Text(); got != "incompatible with https://hub: the hub speaks protocol 2 and this link speaks 1: upgrade the project" {
		t.Errorf("incompatible: %q", got)
	}
}

// answering is a link that answers one request, as the verb's handler does.
func answering(t *testing.T, link *yamux.Session, answer func(Request, *Lines, *yamux.Stream)) {
	t.Helper()
	go func() {
		stream, err := link.AcceptStream()
		if err != nil {
			return
		}
		defer stream.Close()
		lines := NewLines(stream)
		var request Request
		if lines.Read(&request) == nil {
			answer(request, lines, stream)
		}
	}()
}

func TestAVerbGivesItsStepsAndItsResultAndItsError(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{Hello: Hello{Project: "web"}, features: Features, session: hub}
	answering(t, link, func(q Request, lines *Lines, _ *yamux.Stream) {
		if q.Verb != VerbSpawn || q.Template != "coder" || q.Actor != "user:7" {
			t.Errorf("request %+v", q)
		}
		_ = lines.Write(Reply{Progress: "create container"})
		_ = lines.Write(Reply{Done: true, Result: []byte(`"coder-1"`)})
	})
	var steps []string
	agent, err := peer.Spawn(context.Background(), SpawnRequest{Template: "coder", Actor: "user:7"}, func(s string) { steps = append(steps, s) })
	if err != nil || agent != "coder-1" || len(steps) != 1 {
		t.Fatalf("agent %q, steps %q, err %v", agent, steps, err)
	}

	answering(t, link, func(_ Request, lines *Lines, _ *yamux.Stream) { _ = lines.Write(Reply{Done: true, Error: "no agent"}) })
	if err := peer.Stop(context.Background(), "x"); err == nil || err.Error() != "no agent" {
		t.Errorf("err = %v", err)
	}

	answering(t, link, func(_ Request, lines *Lines, _ *yamux.Stream) { _ = lines.Write(Reply{Done: true, Gone: true}) })
	var gone ErrNoProject
	if _, err := peer.Project(context.Background()); !errors.As(err, &gone) {
		t.Errorf("err = %v", err)
	}
}

func TestWorkspacesAndFilesAskForWhatTheyName(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: Features, session: hub}
	answering(t, link, func(q Request, lines *Lines, _ *yamux.Stream) {
		if q.Verb != VerbWorkspaces {
			t.Errorf("request %+v", q)
		}
		_ = lines.Write(Reply{Done: true, Result: []byte(`[{"Name":"shop","Kind":"git","Worktrees":[{"InstanceID":"01JAB3C4D5E6F7G8H9JKMNPQRS","Name":"coder-1","State":"removed"}]}]`)})
	})
	list, err := peer.Workspaces(context.Background())
	if err != nil || len(list) != 1 || list[0].Worktrees[0].State != WorktreeRemoved {
		t.Fatalf("workspaces %+v, err %v", list, err)
	}

	answering(t, link, func(q Request, lines *Lines, stream *yamux.Stream) {
		if q.Verb != VerbFiles || q.Workspace != "shop" || q.InstanceID != "01JAB3C4D5E6F7G8H9JKMNPQRS" {
			t.Errorf("request %+v", q)
		}
		_ = lines.Write(Reply{Done: true})
		asked, _ := io.ReadAll(io.LimitReader(lines.Rest(), 5))
		_, _ = stream.Write(append([]byte("got "), asked...))
		stream.Close()
	})
	conn, err := peer.DialFiles(context.Background(), "shop", "01JAB3C4D5E6F7G8H9JKMNPQRS")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("GET /"))
	if answer, _ := io.ReadAll(conn); string(answer) != "got GET /" {
		t.Errorf("answer %q", answer)
	}

	answering(t, link, func(_ Request, lines *Lines, _ *yamux.Stream) {
		_ = lines.Write(Reply{Done: true, Error: "there is no volume p_ws.x"})
	})
	if _, err := peer.DialFiles(context.Background(), "x", ""); err == nil || !strings.Contains(err.Error(), "no volume") {
		t.Errorf("err = %v", err)
	}
}

func TestAVerbEndsWithItsContext(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: Features, session: hub}
	answering(t, link, func(Request, *Lines, *yamux.Stream) { time.Sleep(time.Minute) })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := peer.Project(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
}

func TestATerminalCarriesOutputInputAndSizes(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: Features, session: hub}
	got := make(chan string, 1)
	sizes := make(chan Size, 1)
	answering(t, link, func(q Request, lines *Lines, stream *yamux.Stream) {
		_ = lines.Write(Reply{Done: true})
		_, _ = stream.Write([]byte("the screen"))
		var in bytes.Buffer
		err := ReadFrames(lines.Rest(), &in, func(s Size) { sizes <- s })
		if !errors.Is(err, io.EOF) {
			t.Errorf("frames: %v", err)
		}
		got <- in.String()
	})
	input, writer := io.Pipe()
	resize := make(chan Size, 1)
	resize <- Size{Cols: 120, Rows: 40}
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- peer.Attach(context.Background(), "coder", Terminal{In: input, Out: &out, Resize: resize})
	}()
	if s := <-sizes; s.Cols != 120 {
		t.Errorf("size %+v", s)
	}
	_, _ = writer.Write([]byte("typed"))
	writer.Close()
	if text := <-got; text != "typed" {
		t.Errorf("input %q", text)
	}
	if err := <-done; err != nil || out.String() != "the screen" {
		t.Errorf("output %q, err %v", out.String(), err)
	}
}

func TestALongLineIsRefused(t *testing.T) {
	long := strings.Repeat("x", MaxLine+1) + "\n"
	var v any
	if err := NewLines(struct {
		io.Reader
		io.Writer
	}{strings.NewReader(long), io.Discard}).Read(&v); err == nil {
		t.Error("a line over the limit was read")
	}
}

func TestAFrameOverTheLimitIsRefused(t *testing.T) {
	frame := []byte{frameInput, 0xff, 0xff, 0xff, 0xff}
	if err := ReadFrames(bytes.NewReader(frame), io.Discard, func(Size) {}); err == nil {
		t.Error("a frame that claims 4 GiB was read")
	}
}

func TestALongPasteIsCutIntoFrames(t *testing.T) {
	var wire bytes.Buffer
	paste := bytes.Repeat([]byte("x"), 3*maxFrame+1)
	if err := WriteInput(&wire, paste); err != nil {
		t.Fatal(err)
	}
	var in bytes.Buffer
	if err := ReadFrames(&wire, &in, func(Size) {}); !errors.Is(err, io.EOF) || !bytes.Equal(in.Bytes(), paste) {
		t.Errorf("%d bytes, err %v", in.Len(), err)
	}
}

func TestWhatAHubSaysCannotDriveATerminal(t *testing.T) {
	cases := []Status{
		{State: StateApproved, Hub: "https://hub", Project: "p\x1b[2J", Owner: "o\nlinked to another"},
		{State: StateRevoked, Hub: "https://hub", Error: "no\u009b31m"},
		{State: StateUnreachable, Error: "refused\r\x1b[1A"},
		{State: StateIncompatible, Hub: "https://hub", HubRelease: "9\x1b[2J", Error: "upgrade\nthe hub"},
		{State: StateApproved, Hub: "https://hub", HubRelease: "1.0\r\x1b[1A"},
	}
	for _, status := range cases {
		text := status.Text()
		if strings.ContainsAny(text, "\x1b\x07\n\r\u009b") {
			t.Errorf("%+v says %q", status, text)
		}
	}
}

func TestALinkHoldsFewStreamsOpenTowardsTheHub(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: Features, session: hub}
	peer.control = NewLines(silence{})
	go peer.Run(context.Background(), Handlers{})
	var open []*yamux.Stream
	refused := 0
	for range maxFeeds + 3 {
		stream, err := link.OpenStream()
		if err != nil {
			t.Fatal(err)
		}
		lines := NewLines(stream)
		if err := lines.Write(FeedOpen{Feed: FeedStatus}); err != nil {
			t.Fatal(err)
		}
		stream.SetReadDeadline(time.Now().Add(5 * time.Second))
		var start FeedStart
		if err := lines.Read(&start); err != nil {
			refused++
			continue
		}
		open = append(open, stream)
	}
	if len(open) != maxFeeds || refused != 3 {
		t.Errorf("%d streams were served and %d refused, want %d and 3", len(open), refused, maxFeeds)
	}
	open[0].Close() // a feed that ended leaves room for its next try
	// the hub hears of the end when it gets there, so a try can come before the room does, as a link's next try would
	deadline := time.Now().Add(5 * time.Second)
	for {
		again, err := link.OpenStream()
		if err != nil {
			t.Fatal(err)
		}
		lines := NewLines(again)
		if err := lines.Write(FeedOpen{Feed: FeedStatus}); err != nil {
			t.Fatal(err)
		}
		again.SetReadDeadline(time.Now().Add(5 * time.Second))
		var start FeedStart
		err = lines.Read(&start)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a feed opened again after one ended: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestClosedSaysTheConnectionEnded(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: Features, session: hub}
	select {
	case <-peer.Closed():
		t.Fatal("closed while it runs")
	default:
	}
	link.Close()
	select {
	case <-peer.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the end of the connection was not noticed")
	}
}

func TestPreviewTemplates(t *testing.T) {
	for template, want := range map[string]bool{
		"https://%s-p1.example.net/":       true,
		"http://%s.preview.localhost:8081": true,
		"https://example.net/":             false,
		"https://example.net/%s":           false,
		"https://%s.%s.example.net/":       false,
		"https://%s.example.net/%d":        false,
		"ftp://%s.example.net/":            false,
		"https://u:p@%s.example.net/":      false,
		"%s":                               false,
		"https://%s." + strings.Repeat("a", MaxPreviewTemplate) + "/": false,
	} {
		if got := ValidPreviewTemplate(template); got != want {
			t.Errorf("%q: %v", template, got)
		}
	}
}

func TestTheEventsFeedStartsWhereTheHubSaysAndCarriesEvents(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: Features, session: hub, control: NewLines(silence{})}
	got := make(chan Event, 1)
	go peer.Run(context.Background(), Handlers{
		After:  func() (int, error) { return 41, nil },
		Since:  func() time.Time { t.Error("the audit's start was asked for the events feed"); return time.Time{} },
		Events: func(e Event) { got <- e },
	})
	stream, err := link.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	lines := NewLines(stream)
	if err := lines.Write(FeedOpen{Feed: FeedEvents}); err != nil {
		t.Fatal(err)
	}
	var start FeedStart
	if err := lines.Read(&start); err != nil || start.After != 41 {
		t.Fatalf("start = %+v, %v", start, err)
	}
	sent := Event{Seq: 42, Type: "message", AgentID: "01JAB3C4D5E6F7G8H9JKMNPQRS", AgentName: "coder", Actor: "agent:01JAB3C4D5E6F7G8H9JKMNPQRS", ID: "m1", To: "user:7", Kind: "question", Text: "where?", Choices: []string{"a", "b"}}
	if err := lines.Write(sent); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-got:
		if e.Seq != 42 || e.To != "user:7" || e.Kind != "question" || len(e.Choices) != 2 || e.Text != "where?" {
			t.Errorf("event = %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event never came")
	}
}

func TestAHubThatCannotTellWhereItIsEndsTheEventsFeed(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: Features, session: hub, control: NewLines(silence{})}
	go peer.Run(context.Background(), Handlers{After: func() (int, error) { return 0, errors.New("the database is away") }})
	stream, err := link.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	lines := NewLines(stream)
	if err := lines.Write(FeedOpen{Feed: FeedEvents}); err != nil {
		t.Fatal(err)
	}
	var start FeedStart
	if err := lines.Read(&start); err == nil {
		t.Errorf("the feed began at %+v", start)
	}
}

func TestAHubWithNoWordOnTheEventsFeedGetsOnlyWhatComes(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: Features, session: hub, control: NewLines(silence{})}
	go peer.Run(context.Background(), Handlers{})
	stream, err := link.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	lines := NewLines(stream)
	if err := lines.Write(FeedOpen{Feed: FeedEvents}); err != nil {
		t.Fatal(err)
	}
	var start FeedStart
	if err := lines.Read(&start); err != nil || start.After != -1 {
		t.Errorf("start = %+v, %v", start, err)
	}
}

func TestAHubOfAnotherVersionRefusesThisOne(t *testing.T) {
	other := &Greeter{Hub: address, Protocol: Version + 2}
	_, greeting, err := handshake{protocol: Version, hub: address, key: newKey(t), greeter: other}.run(t)
	if err == nil || greeting.Protocol != Version+2 || !strings.Contains(greeting.Refused, "upgrade the project") {
		t.Errorf("greeting %+v, err %v", greeting, err)
	}
}
