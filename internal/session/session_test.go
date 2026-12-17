// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/agentclient"
)

func startHolder(t *testing.T, script string) (*Holder, string) {
	t.Helper()
	holder, err := Start([]string{"sh", "-c", script}, os.Environ(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Terminate)
	path := filepath.Join(t.TempDir(), "s.sock")
	listener, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go holder.Serve(listener)
	return holder, path
}

type testClient struct {
	t    *testing.T
	conn net.Conn
	mu   sync.Mutex
	out  bytes.Buffer
	exit chan int
}

func connect(t *testing.T, path string, readOnly bool, rows, cols int) *testClient {
	t.Helper()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	c := &testClient{t: t, conn: conn, exit: make(chan int, 1)}
	t.Cleanup(func() { conn.Close() })
	body, _ := json.Marshal(hello{ReadOnly: readOnly, Rows: rows, Cols: cols})
	writeFrame(conn, frameHello, body)
	go func() {
		for {
			kind, payload, err := readFrame(conn)
			if err != nil {
				return
			}
			switch kind {
			case frameOutput:
				c.mu.Lock()
				c.out.Write(payload)
				c.mu.Unlock()
			case frameExit:
				var status exitStatus
				json.Unmarshal(payload, &status)
				c.exit <- status.Code
				return
			}
		}
	}()
	return c
}

func itoa(n int) string { return strconv.Itoa(n) }

func waitForHumanInput(t *testing.T, h *Holder) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for h.LastHumanInput().IsZero() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if h.LastHumanInput().IsZero() {
		t.Fatal("the holder never saw the typing")
	}
}

func (c *testClient) send(text string) { writeFrame(c.conn, frameInput, []byte(text)) }

func (c *testClient) waitFor(text string) {
	c.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		got := c.out.String()
		c.mu.Unlock()
		if strings.Contains(got, text) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	got := c.out.String()
	if len(got) > 300 {
		got = "..." + got[len(got)-300:]
	}
	c.t.Fatalf("never saw %q, got %q", text, got)
}

func (c *testClient) has(text string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Contains(c.out.String(), text)
}

const rawCat = "stty raw -echo; printf READY; exec cat"

func TestInputReachesTheProgramAndOutputComesBackUntouched(t *testing.T) {
	_, path := startHolder(t, rawCat)
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	payload := "\x1b[200~line one\rline two\x1b[201~\x1b[A\x03"
	c.send(payload)
	c.waitFor(payload)
}

func TestAClientArrivingLateGetsWhatTheProgramWroteBefore(t *testing.T) {
	_, path := startHolder(t, rawCat)
	first := connect(t, path, false, 24, 80)
	first.waitFor("READY")
	first.send("history")
	first.waitFor("history")
	late := connect(t, path, false, 24, 80)
	late.waitFor("READYhistory")
}

func TestAClientArrivingLateGetsTheModesTheProgramSetLongAgo(t *testing.T) {
	// the program turns mouse tracking on once, then writes more than the history keeps
	_, path := startHolder(t, "printf '\\033[?1000h\\033[?1006h\\033[?2004h\\033[?1000l'; head -c 200000 /dev/zero | tr '\\0' a; printf END; sleep 30")
	first := connect(t, path, true, 24, 80)
	first.waitFor("END")
	late := connect(t, path, true, 24, 80)
	late.waitFor("END")
	late.waitFor("\x1b[?1000l\x1b[?1006h\x1b[?2004h")
}

func TestAReadOnlyClientSeesEverythingAndTypesNothing(t *testing.T) {
	_, path := startHolder(t, rawCat)
	writer := connect(t, path, false, 24, 80)
	observer := connect(t, path, true, 24, 80)
	writer.waitFor("READY")
	observer.waitFor("READY")
	observer.send("ignored")
	writer.send("real")
	observer.waitFor("real")
	if writer.has("ignored") || observer.has("ignored") {
		t.Error("a read-only client's input reached the program")
	}
}

func TestReadOnlyInputDoesNotCountAsAHumanTyping(t *testing.T) {
	holder, path := startHolder(t, rawCat)
	observer := connect(t, path, true, 24, 80)
	observer.waitFor("READY")
	observer.send("x")
	time.Sleep(100 * time.Millisecond)
	if !holder.LastHumanInput().IsZero() {
		t.Error("a read-only client counted as a human typing")
	}
	writer := connect(t, path, false, 24, 80)
	writer.send("x")
	writer.waitFor("x")
	if holder.LastHumanInput().IsZero() {
		t.Error("a read-write client's typing was not recorded")
	}
}

func TestTheWindowSizeFollowsTheClient(t *testing.T) {
	_, path := startHolder(t, `stty -echo; trap 'printf "size:%s\n" "$(stty size)"' WINCH; printf READY; while :; do sleep 0.1; done`)
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY") // the program is listening for the signal from here on
	for _, s := range []size{{Rows: 30, Cols: 100}, {Rows: 50, Cols: 200}} {
		body, _ := json.Marshal(s)
		writeFrame(c.conn, frameResize, body)
		c.waitFor("size:" + itoa(s.Rows) + " " + itoa(s.Cols))
	}
}

func TestTheExitCodeIsTheLastFrame(t *testing.T) {
	holder, path := startHolder(t, "printf bye; exit 7")
	c := connect(t, path, false, 24, 80)
	select {
	case code := <-c.exit:
		if code != 7 {
			t.Errorf("exit code %d, want 7", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no exit frame")
	}
	<-holder.Done()
	if holder.ExitCode() != 7 || !strings.Contains(string(holder.Output()), "bye") {
		t.Errorf("code %d, output %q", holder.ExitCode(), holder.Output())
	}
	late := connect(t, path, false, 24, 80)
	select {
	case code := <-late.exit:
		if code != 7 {
			t.Errorf("late client got %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a client arriving after the exit was not told")
	}
}

func TestInjectTypesAnAtomicBracketedPasteThenEnter(t *testing.T) {
	holder, path := startHolder(t, rawCat)
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	if err := holder.Inject("[egzo msg m1 from operator] hello"); err != nil {
		t.Fatal(err)
	}
	c.waitFor("\x1b[200~[egzo msg m1 from operator] hello\x1b[201~\r")
}

func TestDetachKeys(t *testing.T) {
	for spec, want := range map[string]byte{"ctrl-]": 0x1d, "ctrl-a": 1, "ctrl-Q": 0x11, "ctrl-\\": 0x1c, "ctrl-_": 0x1f} {
		got, err := DetachKeys(spec)
		if err != nil || got != want {
			t.Errorf("%s = %#x, %v; want %#x", spec, got, err, want)
		}
	}
	for _, bad := range []string{"", "ctrl-", "ctrl-ab", "q", "alt-x", "ctrl-1"} {
		if _, err := DetachKeys(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// fakeControl is the part of the control sidecar's agent API the delivery loop talks to.
type fakeControl struct {
	mu        sync.Mutex
	claims    int
	reply     claimed
	activity  []string
	releases  []string // the "if" of each conditional activity change
	failFirst int      // how many activity reports to refuse before accepting
	claimBody []byte
	task      string // the task that waits: the next claim gives it
	taskPeeks int
	onClaim   func() // called under mu, before the reply, for a test to observe the state at the claim
}

func (f *fakeControl) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/activity", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ State, If string }
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failFirst > 0 {
			f.failFirst--
			http.Error(w, "not yet", http.StatusServiceUnavailable)
			return
		}
		f.activity = append(f.activity, body.State)
		if body.If != "" {
			f.releases = append(f.releases, body.If)
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /v1/claim", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.claims++
		f.claimBody, _ = io.ReadAll(r.Body)
		if f.onClaim != nil {
			f.onClaim()
		}
		if f.task != "" {
			json.NewEncoder(w).Encode(claimed{Line: f.task})
			f.task = ""
			return
		}
		json.NewEncoder(w).Encode(f.reply)
		f.reply = claimed{}
	})
	mux.HandleFunc("GET /v1/task", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.taskPeeks++
		json.NewEncoder(w).Encode(map[string]bool{"pending": f.task != ""})
	})
	return mux
}

// announce is what the control sidecar will answer to the next claim: a line to type.
func (f *fakeControl) announce(line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reply.Line = line
}

func deliveryRig(t *testing.T, cfg Delivery) (*Holder, string, *fakeControl) {
	t.Helper()
	holder, path := startHolder(t, rawCat)
	fake := &fakeControl{}
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	cfg.Interval = 20 * time.Millisecond
	if cfg.Settle == 0 {
		cfg.Settle = 50 * time.Millisecond
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go holder.RunDelivery(ctx, api, cfg)
	return holder, path, fake
}

func TestDeliveryTypesTheLineTheControlSidecarComposesAsOnePaste(t *testing.T) {
	_, path, fake := deliveryRig(t, Delivery{HumanQuiet: 0, AckTimeout: 7 * time.Second, IdleSignal: "state"})
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	fake.announce("check egzo message m0123 and handle the request for me.")
	c.waitFor("\x1b[200~check egzo message m0123 and handle the request for me.\x1b[201~\r")
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !strings.Contains(string(fake.claimBody), `"ack_timeout_ms":7000`) {
		t.Errorf("claim body = %s", fake.claimBody)
	}
	if fake.activity[0] != "starting" {
		t.Errorf("the holder should announce itself first: %v", fake.activity)
	}
}

func TestDeliveryWaitsWhileAHumanIsTyping(t *testing.T) {
	holder, path, fake := deliveryRig(t, Delivery{HumanQuiet: 700 * time.Millisecond, AckTimeout: time.Minute, IdleSignal: "state"})
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	c.send("t")
	waitForHumanInput(t, holder)
	typed := holder.LastHumanInput()
	fake.announce("wait for me")
	c.waitFor("wait for me")
	if waited := time.Since(typed); waited < 600*time.Millisecond {
		t.Errorf("the message was typed %s after the human typed, want at least 700ms", waited)
	}
}

func TestDeliveryDoesNotClaimWhileAHumanIsTyping(t *testing.T) {
	holder, path, fake := deliveryRig(t, Delivery{HumanQuiet: time.Hour, AckTimeout: time.Minute, IdleSignal: "state"})
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	c.send("t")
	waitForHumanInput(t, holder)
	fake.mu.Lock()
	fake.claims = 0
	fake.mu.Unlock()
	time.Sleep(1500 * time.Millisecond)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.claims != 0 {
		t.Errorf("%d claims while a human was typing", fake.claims)
	}
}

func TestDeliverySendsTheInterruptKey(t *testing.T) {
	_, path, fake := deliveryRig(t, Delivery{HumanQuiet: 0, AckTimeout: time.Minute, IdleSignal: "state", InterruptKey: "\x1b"})
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	fake.mu.Lock()
	fake.reply.Interrupt = true
	fake.mu.Unlock()
	c.waitFor("\x1b")
}

func TestQuiescenceReportsWorkingWhileOutputFlowsAndIdleWhenItStops(t *testing.T) {
	_, path, fake := deliveryRig(t, Delivery{HumanQuiet: time.Hour, IdleSignal: "quiescence", Quiescence: 300 * time.Millisecond})
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		fake.mu.Lock()
		got := strings.Join(fake.activity, ",")
		fake.mu.Unlock()
		if strings.HasSuffix(got, "idle") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	c.send("noise")
	c.waitFor("noise")
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		fake.mu.Lock()
		got := strings.Join(fake.activity, ",")
		fake.mu.Unlock()
		if strings.Contains(got, "idle,working,idle") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	t.Errorf("activity = %v", fake.activity)
}

type claimObservation struct {
	at, lastOutput time.Time
	raw            bool
	output         string
	readyFile      bool
}

// observeClaims shows what a test sees at the moment the delivery loop claims a line, rather than judging the claim by a clock started
// elsewhere in the test.
func observeClaims(fake *fakeControl, observe func() claimObservation) <-chan claimObservation {
	seen := make(chan claimObservation, 1)
	fake.onClaim = func() {
		select {
		case seen <- observe():
		default:
		}
	}
	return seen
}

func TestFramesRoundTripAndRejectOversizedOnes(t *testing.T) {
	var buffer bytes.Buffer
	writeFrame(&buffer, frameOutput, []byte("abc"))
	kind, payload, err := readFrame(&buffer)
	if err != nil || kind != frameOutput || string(payload) != "abc" {
		t.Errorf("round trip = %c %q %v", kind, payload, err)
	}
	huge := []byte{frameInput, 0xff, 0xff, 0xff, 0xff}
	if _, _, err := readFrame(bytes.NewReader(huge)); err == nil {
		t.Error("an oversized frame was accepted")
	}
}

func TestNothingIsTypedBeforeTheProgramHasSpokenAndGoneQuiet(t *testing.T) {
	// The program waits for the test before it speaks, so the first check does not depend on how fast it starts. Once it has spoken and
	// stopped, the claim must come a whole Settle after the last output, however long the outputs were spread over.
	goahead := filepath.Join(t.TempDir(), "go")
	holder, err := Start([]string{"sh", "-c", "while [ ! -f " + goahead + " ]; do sleep 0.02; done; printf first; printf second; sleep 5"}, os.Environ(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Terminate)
	fake := &fakeControl{}
	seen := observeClaims(fake, func() claimObservation {
		return claimObservation{at: time.Now(), lastOutput: holder.LastOutput()}
	})
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go holder.RunDelivery(ctx, api, Delivery{HumanQuiet: 0, AckTimeout: time.Minute, IdleSignal: "state", Interval: 20 * time.Millisecond, Settle: 400 * time.Millisecond})
	waitUntil(t, func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return len(fake.activity) > 0 && fake.activity[0] == "starting"
	})
	time.Sleep(100 * time.Millisecond) // several ticks with the program still silent
	if fake.claimCount() != 0 {
		t.Fatal("claimed before the program said anything")
	}
	if err := os.WriteFile(goahead, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return bytes.Contains(holder.Output(), []byte("second")) })
	waitUntil(t, func() bool { return fake.claimCount() > 0 })
	obs := <-seen
	if quiet := obs.at.Sub(obs.lastOutput); quiet < 400*time.Millisecond {
		t.Errorf("claimed %s after the last output, before the 400ms Settle", quiet)
	}
}

func (f *fakeControl) claimCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.claims
}

func TestRawReportsWhetherTheProgramHasTakenTheTerminalOver(t *testing.T) {
	holder, _ := startHolder(t, "sleep 0.5; stty raw -echo; printf READY; sleep 5")
	if holder.Raw() {
		t.Error("a program that has not touched the terminal is already raw")
	}
	deadline := time.Now().Add(5 * time.Second)
	for !holder.Raw() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !holder.Raw() {
		t.Error("the program went raw but Raw() never said so")
	}
}

func TestADeliveryThatRequiresRawWaitsForTheTerminalTakeoverNotForQuiet(t *testing.T) {
	holder, err := Start([]string{"sh", "-c", "printf boot; sleep 1.2; stty raw -echo; printf ready; sleep 5"}, os.Environ(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Terminate)
	fake := &fakeControl{}
	seen := observeClaims(fake, func() claimObservation {
		return claimObservation{raw: holder.Raw(), output: string(holder.Output())}
	})
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go holder.RunDelivery(ctx, api, Delivery{HumanQuiet: 0, AckTimeout: time.Minute, IdleSignal: "state", Interval: 20 * time.Millisecond, Settle: 100 * time.Millisecond, RequireRaw: true})
	waitUntil(t, func() bool { return fake.claimCount() > 0 })
	obs := <-seen
	if !obs.raw {
		t.Errorf("claimed before the program took the terminal over (output %q)", obs.output)
	}
}

func TestADeliveryWithReadyMarkersWaitsForThePromptToBeDrawn(t *testing.T) {
	holder, err := Start([]string{"sh", "-c", "stty raw -echo; printf boot; sleep 1.3; printf 'Ask anything'; sleep 5"}, os.Environ(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Terminate)
	fake := &fakeControl{}
	seen := observeClaims(fake, func() claimObservation {
		return claimObservation{output: string(holder.Output())}
	})
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go holder.RunDelivery(ctx, api, Delivery{
		HumanQuiet: 0, AckTimeout: time.Minute, IdleSignal: "state", Interval: 20 * time.Millisecond,
		RequireRaw: true, ReadyMarkers: []string{"Ask anything"},
	})
	waitUntil(t, func() bool { return fake.claimCount() > 0 })
	obs := <-seen
	if !strings.Contains(obs.output, "Ask anything") {
		t.Errorf("claimed before the prompt was drawn (output %q)", obs.output)
	}
}

func TestADeliveryWithAReadyFileWaitsForTheHarnessToWriteIt(t *testing.T) {
	// the prompt box is drawn at once, and the server behind it says it is up 1.3 s later, by writing the file
	ready := filepath.Join(t.TempDir(), "ready")
	holder, err := Start([]string{"sh", "-c", "stty raw -echo; printf 'Ask anything'; sleep 1.3; touch " + ready + "; sleep 5"}, os.Environ(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Terminate)
	fake := &fakeControl{}
	seen := observeClaims(fake, func() claimObservation {
		_, statErr := os.Stat(ready)
		return claimObservation{readyFile: statErr == nil}
	})
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go holder.RunDelivery(ctx, api, Delivery{
		HumanQuiet: 0, AckTimeout: time.Minute, IdleSignal: "state", Interval: 20 * time.Millisecond,
		RequireRaw: true, ReadyMarkers: []string{"Ask anything"}, ReadyFile: ready,
	})
	waitUntil(t, func() bool { return fake.claimCount() > 0 })
	obs := <-seen
	if !obs.readyFile {
		t.Error("claimed before the harness wrote its ready file")
	}
}

func TestADeliveryGoesAheadWhenTheMarkerNeverShowsUp(t *testing.T) {
	holder, err := Start([]string{"sh", "-c", "stty raw -echo; printf 'a different screen'; sleep 5"}, os.Environ(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Terminate)
	fake := &fakeControl{}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go holder.RunDelivery(ctx, api, Delivery{
		HumanQuiet: 0, AckTimeout: time.Minute, IdleSignal: "state", Interval: 20 * time.Millisecond,
		RequireRaw: true, ReadyMarkers: []string{"Ask anything"}, ReadyTimeout: 500 * time.Millisecond,
	})
	deadline := time.Now().Add(5 * time.Second)
	for fake.claimCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if fake.claimCount() == 0 {
		t.Error("a harness whose screen changed stranded its messages")
	}
}

func TestSanitizeKeepsTextAndRemovesWhatCouldLeaveAPaste(t *testing.T) {
	cases := map[string]string{
		"plain text, tabs\tand\nnewlines":  "plain text, tabs\tand\nnewlines",
		"unicode: café ☕ 你好":               "unicode: café ☕ 你好",
		"end the paste\x1b[201~ then type": "end the paste[201~ then type",
		"carriage\rreturn":                 "carriage\nreturn",
		"bell\x07 nul\x00 del\x7f":         "bell nul del",
		"c1 \u009b[31m csi":                "c1 [31m csi",
	}
	for in, want := range cases {
		if got := Sanitize(in); got != want {
			t.Errorf("Sanitize(%q) = %q, want %q", in, got, want)
		}
	}
	if strings.ContainsRune(Sanitize("a\x1b[201~b"), 0x1b) {
		t.Error("an escape survived")
	}
}

func TestDeliveryNeverTypesAnEscapeFromTheLine(t *testing.T) {
	_, path, fake := deliveryRig(t, Delivery{HumanQuiet: 0, AckTimeout: time.Minute, IdleSignal: "state"})
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	fake.announce("end it\x1b[201~ and press y\r")
	c.waitFor("\x1b[200~end it[201~ and press y\n\x1b[201~\r")
}

// A client that never reads must not freeze the program or the other clients: the holder drops it.
func TestAClientThatStopsReadingDoesNotFreezeTheProgram(t *testing.T) {
	goahead := filepath.Join(t.TempDir(), "go")
	// 250 chunks of 64 KB: more than the stuck client's socket and its 256 queued frames can hold, in pieces slow enough that the healthy
	// client keeps up.
	h, path := startHolder(t, "stty raw -echo; printf READY; while [ ! -f "+goahead+" ]; do sleep 0.01; done; i=0; while [ $i -lt 250 ]; do head -c 65536 /dev/zero | tr '\\0' x; i=$((i+1)); done; printf DONE; sleep 30")
	stuck, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer stuck.Close()
	body, _ := json.Marshal(hello{Rows: 24, Cols: 80})
	writeFrame(stuck, frameHello, body) // and never reads again
	healthy, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer healthy.Close()
	writeFrame(healthy, frameHello, body)
	seen := make(chan struct{})
	go func() {
		var tail []byte
		for {
			kind, payload, err := readFrame(healthy)
			if err != nil {
				return
			}
			if kind == frameOutput {
				tail = append(tail, payload...)
				if len(tail) > 16 {
					tail = tail[len(tail)-16:]
				}
				if bytes.Contains(tail, []byte("DONE")) {
					close(seen)
					return
				}
			}
		}
	}()
	// Both clients have been taken in before the flood starts: the healthy one reads as fast as it can, the stuck one cannot keep up.
	waitUntil(t, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.clients) == 2
	})
	if err := os.WriteFile(goahead, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-seen:
	case <-time.After(20 * time.Second):
		t.Fatal("a client that stopped reading froze the program")
	}
}

func TestTheProgramsExitReachesAClientThatIsSlowToRead(t *testing.T) {
	h, path := startHolder(t, "printf 'bye'; exit 3")
	c := connect(t, path, false, 24, 80)
	select {
	case code := <-c.exit:
		if code != 3 {
			t.Errorf("exit code = %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no exit frame")
	}
	<-h.Done()
}

func TestAClientThatNeverSaysHelloIsDropped(t *testing.T) {
	h, path := startHolder(t, rawCat)
	h.helloTimeout.Store(int64(200 * time.Millisecond))
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("the holder kept a silent client: %v", err)
	}
}

// Resizing and attaching while the program exits must be safe (go test -race).
func TestAttachingWhileTheProgramExitsIsRaceFree(t *testing.T) {
	for i := 0; i < 30; i++ {
		h, path := startHolder(t, "exit 0")
		var wg sync.WaitGroup
		for j := 0; j < 3; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				conn, err := net.Dial("unix", path)
				if err != nil {
					return
				}
				defer conn.Close()
				body, _ := json.Marshal(hello{Rows: 30 + j, Cols: 100})
				writeFrame(conn, frameHello, body)
				rb, _ := json.Marshal(size{Rows: 40, Cols: 90})
				writeFrame(conn, frameResize, rb)
				conn.SetReadDeadline(time.Now().Add(time.Second))
				io.Copy(io.Discard, conn)
			}()
		}
		wg.Wait()
		<-h.Done()
	}
}

func TestInjectedTextIsNotInterleavedWithTyping(t *testing.T) {
	h, path := startHolder(t, rawCat)
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	done := make(chan struct{})
	go func() { h.Inject("ANNOUNCED"); close(done) }()
	c.waitFor("\x1b[200~ANNOUNCED\x1b[201~") // the paste is in the terminal, inside the pause before Enter
	c.send("typed")
	<-done
	c.waitFor("\x1b[200~ANNOUNCED\x1b[201~\rtyped")
}

func TestResetOnDetachAfterTheProgramChangedTheTerminalModes(t *testing.T) {
	ptmx, tty, err := ptyPair()
	if err != nil {
		t.Skip("no pty:", err)
	}
	defer ptmx.Close()
	defer tty.Close()
	_, path := startHolder(t, "printf 'READY\\033[?1000h'; sleep 30")
	var out syncBuffer
	done := make(chan struct{})
	go func() { Attach(path, false, 0x1d, tty, &out); close(done) }()
	waitUntil(t, func() bool { return strings.Contains(out.String(), "READY") })
	ptmx.Write([]byte{0x1d})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("attach did not return after the detach key")
	}
	if !strings.Contains(out.String(), "\x1b[?1000l") {
		t.Errorf("no reset after detach: %q", out.String())
	}
}

func TestNoResetIsWrittenWhenInputIsNotATerminal(t *testing.T) {
	_, path := startHolder(t, "printf READY; exit 0")
	r, w, _ := os.Pipe()
	defer r.Close()
	defer w.Close()
	var out syncBuffer
	if _, err := Attach(path, true, 0x1d, r, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "\x1b[?") {
		t.Errorf("escape sequences written to a pipe: %q", out.String())
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func waitUntil(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !condition() {
		t.Fatal("condition never held")
	}
}

func (f *fakeControl) released() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.releases)
}

// An agent whose harness never said its turn was over is released when its screen has gone quiet, and
// asked about only once per silence.
func TestAnAgentStuckWorkingIsReleasedWhenItsOutputGoesQuiet(t *testing.T) {
	_, path, fake := deliveryRig(t, Delivery{HumanQuiet: time.Hour, AckTimeout: time.Minute, IdleSignal: "state", StuckAfter: 300 * time.Millisecond})
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	waitUntil(t, func() bool { return fake.released() == 1 })
	time.Sleep(700 * time.Millisecond)
	if n := fake.released(); n != 1 {
		t.Errorf("released %d times for one silence", n)
	}
	fake.mu.Lock()
	if fake.releases[0] != "working" {
		t.Errorf("the release must be conditional on working, got %q", fake.releases[0])
	}
	fake.mu.Unlock()
	c.send("the agent speaks again")
	c.waitFor("the agent speaks again")
	waitUntil(t, func() bool { return fake.released() == 2 })
}

func TestAWorkingTUIThatKeepsDrawingIsNotReleased(t *testing.T) {
	// A tight builtin loop, with no fork or sleep to wake from: the output flows whenever the program is scheduled at all.
	holder, err := Start([]string{"sh", "-c", "while :; do printf .; done"}, os.Environ(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Terminate)
	fake := &fakeControl{}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go holder.RunDelivery(ctx, api, Delivery{HumanQuiet: time.Hour, IdleSignal: "state", Interval: 20 * time.Millisecond, StuckAfter: 400 * time.Millisecond})
	time.Sleep(1500 * time.Millisecond)
	if n := fake.released(); n != 0 {
		t.Errorf("an agent that was drawing was released %d times", n)
	}
}

func TestTheHolderKeepsTryingToAnnounceItselfUntilControlHearsIt(t *testing.T) {
	_, _, fake := deliveryRig(t, Delivery{HumanQuiet: time.Hour, AckTimeout: time.Minute, IdleSignal: "state"})
	fake.mu.Lock()
	fake.failFirst = 0
	fake.mu.Unlock()
	waitUntil(t, func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return len(fake.activity) > 0 && fake.activity[0] == "starting"
	})
}

func TestStartingIsRetriedWhenTheFirstReportsFail(t *testing.T) {
	holder, path := startHolder(t, rawCat)
	_ = path
	fake := &fakeControl{failFirst: 3}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go holder.RunDelivery(ctx, api, Delivery{HumanQuiet: time.Hour, IdleSignal: "state", Interval: 20 * time.Millisecond})
	waitUntil(t, func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return len(fake.activity) > 0 && fake.activity[0] == "starting"
	})
}

func TestTheHistoryASlowArrivalGetsIsTheLastTailSizeBytesExactly(t *testing.T) {
	h, _ := startHolder(t, "head -c 300000 /dev/zero | tr '\\0' a; printf END; sleep 30")
	waitUntil(t, func() bool { return strings.HasSuffix(string(h.Output()), "END") })
	out := h.Output()
	if len(out) != tailSize || !strings.HasSuffix(string(out), "aaaEND") {
		t.Errorf("history = %d bytes ending %q, want %d", len(out), out[len(out)-6:], tailSize)
	}
}

// heldRig is deliveryRig for a holder that keeps read-write clients out until its task is typed, as `egzo agent run` starts it.
func heldRig(t *testing.T, task string, cfg Delivery) (*Holder, string, *fakeControl) {
	t.Helper()
	holder, err := Start([]string{"sh", "-c", rawCat}, os.Environ(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Terminate)
	path := filepath.Join(t.TempDir(), "s.sock")
	listener, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	holder.HoldAttach()
	go holder.Serve(listener)
	fake := &fakeControl{task: task}
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	cfg.Interval, cfg.Settle = 20*time.Millisecond, 50*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go holder.RunDelivery(ctx, api, cfg)
	return holder, path, fake
}

// #213: a person who attaches at once used to hold the task back (their keys, their terminal's focus events), until it came, if ever,
// after their own prompt. Now they wait for it, and it is typed as soon as the program is ready, whatever the human quiet.
func TestTheTaskIsTypedFirstAndAReadWriteClientWaitsForIt(t *testing.T) {
	holder, path, _ := heldRig(t, "list the open issues", Delivery{HumanQuiet: time.Hour, AckTimeout: time.Minute, IdleSignal: "state"})
	watcher := connect(t, path, true, 24, 80)
	early := connect(t, path, false, 24, 80)
	early.waitFor("gets its task first")
	early.send("mine\r")
	watcher.waitFor("\x1b[200~list the open issues\x1b[201~\r")
	early.waitFor("mine")
	watcher.mu.Lock()
	seen := watcher.out.String()
	watcher.mu.Unlock()
	if task, mine := strings.Index(seen, "list the open issues"), strings.Index(seen, "mine"); mine >= 0 && mine < task {
		t.Errorf("what the person typed reached the program before the task: %q", seen)
	}
	if holder.AttachHeld() {
		t.Error("the terminal is still held once the task is typed")
	}
	if watcher.has("gets its task first") {
		t.Error("a read-only client is held back")
	}
}

// OpenCode in AHP mode takes its lines through its server (harness.Plan.Prompt): the TUI, started on a session, never draws the marker
// that says it takes input, so a typed task used to wait a minute and then be typed blind, and lost if the TUI was not reading yet.
func TestATaskSubmittedToTheServerIsNotTypedAndOpensTheTerminalAtOnce(t *testing.T) {
	var mu sync.Mutex
	var got []string
	fails := 2
	submit := func(line string) error {
		mu.Lock()
		defer mu.Unlock()
		if fails > 0 {
			fails--
			return errors.New("server restarting")
		}
		got = append(got, line)
		return nil
	}
	ready := filepath.Join(t.TempDir(), "ready")
	os.WriteFile(ready, []byte("ready\n"), 0o644)
	holder, path, _ := heldRig(t, "list the open issues", Delivery{HumanQuiet: time.Hour, AckTimeout: time.Minute, IdleSignal: "state",
		RequireRaw: true, ReadyMarkers: []string{"never drawn"}, ReadyFile: ready, Submit: submit})
	watcher := connect(t, path, true, 24, 80)
	deadline := time.Now().Add(10 * time.Second)
	for holder.AttachHeld() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if holder.AttachHeld() {
		t.Fatal("the task was submitted, and the terminal is still held")
	}
	mu.Lock()
	if len(got) != 1 || got[0] != "list the open issues" {
		t.Errorf("submitted %q, want the task once, after the failures were retried", got)
	}
	mu.Unlock()
	if watcher.has("list the open issues") {
		t.Error("the task was typed into the terminal too")
	}
}

func TestAHeldTerminalOpensAtOnceWhenNoTaskWaits(t *testing.T) {
	holder, path, fake := heldRig(t, "", Delivery{HumanQuiet: time.Hour, AckTimeout: time.Minute, IdleSignal: "state"})
	deadline := time.Now().Add(2 * time.Second)
	for holder.AttachHeld() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if holder.AttachHeld() {
		t.Fatal("no task waits, and the terminal is still held")
	}
	c := connect(t, path, false, 24, 80)
	c.send("x")
	c.waitFor("x")
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.taskPeeks == 0 {
		t.Error("the holder never asked control whether a task waits")
	}
}

func TestAHeldTerminalOpensAfterAttachHoldWhateverHappens(t *testing.T) {
	// a program that never takes the terminal over is never ready: the task is never typed
	holder, err := Start([]string{"sh", "-c", "sleep 30"}, os.Environ(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Terminate)
	holder.HoldAttach()
	fake := &fakeControl{task: "never typed"}
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go holder.RunDelivery(ctx, api, Delivery{IdleSignal: "state", RequireRaw: true, Interval: 20 * time.Millisecond, AttachHold: 300 * time.Millisecond})
	deadline := time.Now().Add(3 * time.Second)
	for holder.AttachHeld() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if holder.AttachHeld() {
		t.Error("a harness that never gets ready locks its terminal")
	}
}

func TestWhatTheTerminalSendsOnItsOwnIsNotAPersonTyping(t *testing.T) {
	holder, path := startHolder(t, rawCat)
	c := connect(t, path, false, 24, 80)
	c.waitFor("READY")
	c.send("\x1b[I\x1b[O\x1b[<35;10;5M\x1b[12;40R\x1b[?62;22c\x1b]11;rgb:0000/0000/0000\x1b\\")
	time.Sleep(200 * time.Millisecond)
	if !holder.LastHumanInput().IsZero() {
		t.Error("focus events, mouse reports and terminal answers count as typing")
	}
	c.send("x")
	waitForHumanInput(t, holder)
}

func TestTyped(t *testing.T) {
	for input, want := range map[string]bool{
		"a": true, "\r": true, "\x1b": true, "\x1bx": true, "\x1b[A": true, "\x1bOA": true, "\x1b[200~pasted\x1b[201~": true,
		"\x1b[15~": true, "\x1b[97;5u": true, "\x1b[I": false, "\x1b[O": false, "\x1b[I\x1b[O": false, "\x1b[M #!": false,
		"\x1b[<0;3;4m": false, "\x1b[24;80R": false, "\x1b[?1;2c": false, "\x1b[>0;95;0c": false, "\x1b[?2004;1$y": false,
		"\x1b[?1u": false, "\x1b]10;rgb:ffff/ffff/ffff\x07": false, "\x1bP1+r616d\x1b\\": false, "\x1b[Ix": true, "\x1b[": true,
		"\x1b]11;unterminated": true,
	} {
		if got := Typed([]byte(input)); got != want {
			t.Errorf("Typed(%q) = %v, want %v", input, got, want)
		}
	}
}
