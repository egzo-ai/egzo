package hub

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/push"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
)

// pushSink is a fake push service: it records each request, decrypts the aes128gcm body with the subscription's private key,
// and answers with the status a test configured for that endpoint. Tests inject its TLS client through FeedOptions.PushClient.
type pushSink struct {
	t      *testing.T
	server *httptest.Server

	mu       sync.Mutex
	status   map[string]int
	requests map[string]int
	received map[string][]sinkPush
	subs     map[string]sinkSub
	gates    map[string]*sinkGate
}

type sinkGate struct {
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

type sinkSub struct {
	private *ecdh.PrivateKey
	auth    []byte
}

type sinkPush struct {
	header  http.Header
	body    []byte
	payload []byte
	err     error
}

func newPushSink(t *testing.T) *pushSink {
	t.Helper()
	s := &pushSink{t: t, status: map[string]int{}, requests: map[string]int{}, received: map[string][]sinkPush{}, subs: map[string]sinkSub{}, gates: map[string]*sinkGate{}}
	s.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/push/")
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		s.mu.Lock()
		sub, ok := s.subs[name]
		status := s.status[name]
		gate := s.gates[name]
		s.requests[name]++
		s.mu.Unlock()
		if gate != nil {
			gate.once.Do(func() { close(gate.started) })
			<-gate.release
		}
		entry := sinkPush{header: r.Header.Clone(), body: body}
		if ok {
			entry.payload, entry.err = decryptPush(body, sub.private, sub.auth)
		} else {
			entry.err = push.ErrBadSubscription
		}
		s.mu.Lock()
		s.received[name] = append(s.received[name], entry)
		s.mu.Unlock()
		if status == 0 {
			status = http.StatusCreated
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(s.server.Close)
	return s
}

// block holds the first request to name until release is called, and returns a channel closed when it arrives.
func (s *pushSink) block(name string) (started <-chan struct{}, release func()) {
	gate := &sinkGate{started: make(chan struct{}), release: make(chan struct{})}
	s.mu.Lock()
	s.gates[name] = gate
	s.mu.Unlock()
	var once sync.Once
	return gate.started, func() { once.Do(func() { close(gate.release) }) }
}

// subscribeOn saves the subscription in st, as POST /api/v1/me/push does.
func (s *pushSink) subscribeOn(t *testing.T, st *store.Store, userID, name string) {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	p256dh := base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
	authB64 := base64.RawURLEncoding.EncodeToString(auth)
	s.mu.Lock()
	s.subs[name] = sinkSub{private: key, auth: auth}
	s.mu.Unlock()
	endpoint := s.server.URL + "/push/" + name
	if err := push.ValidateSubscription(endpoint, p256dh, authB64); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePushSubscription(ctx, store.PushSubscription{Endpoint: endpoint, UserID: userID, P256dh: p256dh, Auth: authB64}); err != nil {
		t.Fatal(err)
	}
}

func (s *pushSink) setStatus(name string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[name] = status
}

func (s *pushSink) count(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[name]
}

func (s *pushSink) last(t *testing.T, name string) sinkPush {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.received[name]
	if len(list) == 0 {
		t.Fatalf("no push reached %s", name)
	}
	return list[len(list)-1]
}

func (s *pushSink) waitCount(t *testing.T, name string, want int) {
	t.Helper()
	eventually(t, strconv.Itoa(want)+" pushes to "+name, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.received[name]) >= want
	})
}

func decryptPush(body []byte, private *ecdh.PrivateKey, auth []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, push.ErrBadSubscription
	}
	salt := body[:16]
	idLen := int(body[20])
	if len(body) < 21+idLen+16 {
		return nil, push.ErrBadSubscription
	}
	asPublicBytes := body[21 : 21+idLen]
	ciphertext := body[21+idLen:]
	asPublic, err := ecdh.P256().NewPublicKey(asPublicBytes)
	if err != nil {
		return nil, err
	}
	shared, err := private.ECDH(asPublic)
	if err != nil {
		return nil, err
	}
	prkKey, err := hkdf.Extract(sha256.New, shared, auth)
	if err != nil {
		return nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(private.PublicKey().Bytes())+string(asPublicBytes), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, err
	}
	for len(plain) > 0 && plain[len(plain)-1] == 0x00 {
		plain = plain[:len(plain)-1]
	}
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		return nil, push.ErrBadSubscription
	}
	return plain[:len(plain)-1], nil
}

// vapidSubject reads the sub claim from an Authorization header made by push.VAPID.
func vapidSubject(header string) string {
	token := strings.TrimPrefix(strings.Split(header, ", k=")[0], "vapid t=")
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var c struct {
		Sub string `json:"sub"`
	}
	_ = json.Unmarshal(claims, &c)
	return c.Sub
}

func messageEvent(agent, from, to, kind, id string) links.Event {
	return links.Event{Type: "message", ID: id, AgentID: fake.IDOf(agent), AgentName: agent, Actor: from, To: to, Kind: kind, Subject: "Subject of " + id, Text: "Body of " + id}
}

func assertNoticePayload(t *testing.T, payload []byte, forbidden ...string) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatalf("push payload is not JSON: %q %v", payload, err)
	}
	if got["title"] != "Something needs you" || got["url"] != "/inbox" {
		t.Errorf("payload = %v", got)
	}
	if len(got) != 3 {
		t.Errorf("payload has more than a notice and a link: %v", got)
	}
	for _, word := range forbidden {
		if strings.Contains(string(payload), word) {
			t.Errorf("the push carries %q: %s", word, payload)
		}
	}
}

func TestAPushFiresWhenARequestOrQuestionEntersAUsersInbox(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob, carol := r.login("alice"), r.login("bob"), r.login("carol")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	web.SetAgent(agent("coder-1", "agent:"+fake.IDOf("lead-1")))

	sink := newPushSink(t)
	r.hub.pushClient = sink.server.Client()
	sink.subscribeOn(t, r.store, alice.ID, "alice")
	sink.subscribeOn(t, r.store, bob.ID, "bob")
	sink.subscribeOn(t, r.store, carol.ID, "carol") // no role on the project: not addressed here

	// A request from an agent to alice pushes alice and nobody else, carrying only the notice and link.
	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+alice.ID, "request", "m1"))
	sink.waitCount(t, "alice", 1)
	if sink.count("bob") != 0 || sink.count("carol") != 0 {
		t.Errorf("a message to alice reached bob=%d carol=%d", sink.count("bob"), sink.count("carol"))
	}
	got := sink.last(t, "alice")
	if got.err != nil {
		t.Fatalf("decrypting the push: %v", got.err)
	}
	assertNoticePayload(t, got.payload, "Subject of m1", "Body of m1", "coder-1", id, "alice")
	if got.header.Get("Content-Encoding") != "aes128gcm" || got.header.Get("TTL") == "" || got.header.Get("Topic") != "egzo-inbox" ||
		got.header.Get("Urgency") != "normal" || !strings.HasPrefix(got.header.Get("Authorization"), "vapid t=") {
		t.Errorf("push headers = %v", got.header)
	}
	eventually(t, "alice's device to record the delivery", func() bool {
		subs, _ := r.store.PushSubscriptionsOfUser(ctx, alice.ID)
		return len(subs) == 1 && !subs[0].LastSuccessAt.IsZero() && subs[0].LastFailureAt.IsZero()
	})
	if sub := vapidSubject(got.header.Get("Authorization")); sub != "https://hub.example.test" {
		t.Errorf("the VAPID subject is %q, want the hub's public URL", sub)
	}
	if len(got.body) > push.MaxPayload+86+16+1 || strings.Contains(string(got.body), "Subject of m1") {
		t.Errorf("the body is not the encrypted notice: %q", got.body)
	}

	// An update or resolution with no request the user sent does not push; a question does.
	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+alice.ID, "update", "m2"))
	web.PushEvent(links.Event{Type: "resolved", ID: "m1", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), Outcome: "done"})
	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+alice.ID, "question", "m3"))
	sink.waitCount(t, "alice", 2)

	// A message an agent addresses to bob pushes bob.
	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+bob.ID, "request", "m4"))
	sink.waitCount(t, "bob", 1)

	// A message to a user who may not hear from the project does not push.
	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+carol.ID, "request", "m5"))
	time.Sleep(100 * time.Millisecond)
	if sink.count("carol") != 0 {
		t.Errorf("a stranger was pushed %d times", sink.count("carol"))
	}
	// A user's own message to an agent is not addressed to them.
	web.PushEvent(messageEvent("coder-1", "user:"+alice.ID, "agent:"+fake.IDOf("coder-1"), "request", "m6"))
	time.Sleep(100 * time.Millisecond)
	if sink.count("alice") != 2 {
		t.Errorf("alice was pushed %d times", sink.count("alice"))
	}
}

func TestAPushFiresForAnAgentReplyOrUpdateOnAUsersOwnRequest(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice := r.login("alice")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	web.SetAgent(agent("coder-1", rbac.Actor(alice.ID)))

	sink := newPushSink(t)
	r.hub.pushClient = sink.server.Client()
	sink.subscribeOn(t, r.store, alice.ID, "alice")
	to := rbac.Actor(alice.ID)
	agentAddr := "agent:" + fake.IDOf("coder-1")
	web.PushEvent(links.Event{Type: "message", ID: "m1", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: to, To: agentAddr, Kind: "request", Subject: "Fix it", Text: "fix it"})
	time.Sleep(100 * time.Millisecond)
	if sink.count("alice") != 0 {
		t.Fatalf("a user's own request pushed them %d times", sink.count("alice"))
	}
	web.PushEvent(links.Event{Type: "message", ID: "m2", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "update", Subject: "Re: Fix it", Text: "working", Re: "m1"})
	sink.waitCount(t, "alice", 1)
	web.PushEvent(links.Event{Type: "message", ID: "m3", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "resolution", Subject: "Re: Fix it", Text: "done", Re: "m1", Outcome: "done"})
	sink.waitCount(t, "alice", 2)

	// An agent closing its own request to the person is already in the archive, not a new inbox message: no push.
	web.PushEvent(links.Event{Type: "message", ID: "m4", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "request", Subject: "May I?", Text: "may I?"})
	sink.waitCount(t, "alice", 3)
	web.PushEvent(links.Event{Type: "message", ID: "m5", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "resolution", Subject: "Re: May I?", Text: "never mind", Re: "m4", Outcome: "done"})
	// A reply whose parent the hub never had does not push either.
	web.PushEvent(links.Event{Type: "message", ID: "m6", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "resolution", Subject: "Re: Unknown", Text: "orphan", Re: "missing", Outcome: "done"})
	// The operator's failure resolution when the agent was removed is a reply the user must see, and it pushes too.
	web.PushEvent(links.Event{Type: "message", ID: "m7", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: to, To: agentAddr, Kind: "request", Subject: "Another", Text: "another"})
	web.PushEvent(links.Event{Type: "message", ID: "m8", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "operator", To: to, Kind: "resolution", Subject: "Re: Another", Text: "agent coder-1 was removed before it could answer", Re: "m7", Outcome: "failed"})
	sink.waitCount(t, "alice", 4)
	time.Sleep(150 * time.Millisecond)
	if sink.count("alice") != 4 {
		t.Errorf("alice was pushed %d times, want 4", sink.count("alice"))
	}
}

func TestAPendingJobApprovalPushesOnlyToApproversWithNoJobDetails(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob, carol := r.login("alice"), r.login("bob"), r.login("carol")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, id, bob.ID, rbac.Owner)
	r.store.SetRole(ctx, id, carol.ID, rbac.User)
	web.SetAgent(agent("coder-1", "operator"))

	sink := newPushSink(t)
	r.hub.pushClient = sink.server.Client()
	sink.subscribeOn(t, r.store, alice.ID, "alice")
	sink.subscribeOn(t, r.store, bob.ID, "bob")
	sink.subscribeOn(t, r.store, carol.ID, "carol")

	web.PushEvent(jobEvent("job.request", "j1", "coder-1", "agent:"+fake.IDOf("coder-1"), hublink.JobPending, ""))
	sink.waitCount(t, "alice", 1)
	sink.waitCount(t, "bob", 1)
	if sink.count("carol") != 0 {
		t.Errorf("a user who cannot approve was pushed %d times", sink.count("carol"))
	}
	got := sink.last(t, "alice")
	if got.err != nil {
		t.Fatalf("decrypting the job push: %v", got.err)
	}
	assertNoticePayload(t, got.payload, "prod-deploy", "./deploy.sh", "j1", "env/DEPLOY_KEY", "kata", "prod", "coder-1", id)

	// A replayed pending snapshot does not push again; another request does.
	web.PushEvent(jobEvent("job.request", "j1", "coder-1", "agent:"+fake.IDOf("coder-1"), hublink.JobPending, ""))
	time.Sleep(100 * time.Millisecond)
	if sink.count("alice") != 1 {
		t.Errorf("a replayed pending job pushed %d times", sink.count("alice"))
	}
	web.PushEvent(jobEvent("job.request", "j2", "coder-1", "agent:"+fake.IDOf("coder-1"), hublink.JobPending, ""))
	sink.waitCount(t, "alice", 2)
	sink.waitCount(t, "bob", 2)
	// Later states of a job are not a new inbox item.
	web.PushEvent(jobEvent("job.running", "j2", "coder-1", "egzo", hublink.JobRunning, ""))
	time.Sleep(100 * time.Millisecond)
	if sink.count("alice") != 2 {
		t.Errorf("a running job pushed: %d", sink.count("alice"))
	}
}

func TestManyEventsForOneUserCoalesceToABoundedNumberOfPushes(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice := r.login("alice")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	web.SetAgent(agent("coder-1", "operator"))
	sink := newPushSink(t)
	r.hub.pushClient = sink.server.Client()
	sink.subscribeOn(t, r.store, alice.ID, "alice")
	started, release := sink.block("alice")

	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+alice.ID, "request", "m0"))
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("the first push never reached the sink")
	}
	const burst = 40
	for i := 1; i <= burst; i++ {
		web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+alice.ID, "request", "m"+strconv.Itoa(i)))
	}
	eventually(t, "all the questions to be kept", func() bool {
		n, _ := r.hub.InboxOpen(ctx, alice)
		return n == burst+1
	})
	release()
	// One push was in flight; at most one more was waiting and the rest were coalesced into it.
	sink.waitCount(t, "alice", 2)
	time.Sleep(150 * time.Millisecond)
	if got := sink.count("alice"); got != 2 {
		t.Errorf("a burst of %d events sent %d pushes, want one in flight and one waiting", burst+1, got)
	}
}

func TestDevicesListTestNotificationAndRemovalArePerUser(t *testing.T) {
	r := newRig(t)
	alice, bob := r.login("alice"), r.login("bob")
	sink := newPushSink(t)
	r.hub.pushClient = sink.server.Client()
	aliceSub := store.PushSubscription{
		Endpoint: sink.server.URL + "/push/alice", UserID: alice.ID, P256dh: "p", Auth: "a",
		UserAgent: "Mozilla/5.0 (Linux; Android 14; Pixel 8) Chrome/131.0.0.0 Mobile Safari/537.36",
	}
	// Use real subscription keys, as POST /me/push would store.
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	aliceSub.P256dh = base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
	aliceSub.Auth = base64.RawURLEncoding.EncodeToString(auth)
	sink.mu.Lock()
	sink.subs["alice"] = sinkSub{private: key, auth: auth}
	sink.mu.Unlock()
	if err := r.store.SavePushSubscription(ctx, aliceSub); err != nil {
		t.Fatal(err)
	}
	devices, err := r.hub.PushDevices(ctx, alice)
	if err != nil || len(devices) != 1 || devices[0].ID == "" || devices[0].UserAgent != aliceSub.UserAgent {
		t.Fatalf("devices = %+v %v", devices, err)
	}
	id := devices[0].ID
	// Another user cannot send to or remove alice's device.
	if err := r.hub.SendTestNotification(ctx, bob, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob testing alice's device = %v", err)
	}
	if err := r.hub.RemovePushDevice(ctx, bob, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob removing alice's device = %v", err)
	}
	if list, _ := r.hub.PushDevices(ctx, alice); len(list) != 1 {
		t.Error("bob's refused removal deleted alice's device")
	}
	clearCooldown := func() {
		r.hub.testPushMu.Lock()
		delete(r.hub.testPushLast, id)
		r.hub.testPushMu.Unlock()
	}
	// A test notification reaches the device, with its own Topic and a test payload, and records the delivery.
	if err := r.hub.SendTestNotification(ctx, alice, id); err != nil {
		t.Fatalf("test notification: %v", err)
	}
	got := sink.last(t, "alice")
	if got.err != nil {
		t.Fatalf("decrypting the test notification: %v", got.err)
	}
	if got.header.Get("Topic") != "egzo-test" || got.header.Get("Urgency") != "normal" {
		t.Errorf("test headers = %v", got.header)
	}
	var payload map[string]any
	if err := json.Unmarshal(got.payload, &payload); err != nil || payload["title"] != "Test notification" || payload["url"] != "/settings/account" {
		t.Errorf("test payload = %s %v", got.payload, err)
	}
	if list, _ := r.hub.PushDevices(ctx, alice); len(list) != 1 || list[0].LastSuccessAt.IsZero() || !list[0].LastFailureAt.IsZero() {
		t.Errorf("delivery history after test = %+v", list)
	}
	// A second test notification to the same device within 10 s is throttled.
	if err := r.hub.SendTestNotification(ctx, alice, id); !errors.Is(err, ErrPushThrottled) {
		t.Errorf("an immediate second test notification = %v, want ErrPushThrottled", err)
	}
	// A refusal records the failure status and returns a PushFailureError safe to show.
	clearCooldown()
	sink.setStatus("alice", http.StatusServiceUnavailable)
	err = r.hub.SendTestNotification(ctx, alice, id)
	var failure PushFailureError
	if !errors.As(err, &failure) || failure.Status != http.StatusServiceUnavailable {
		t.Fatalf("refused test notification = %v", err)
	}
	if list, _ := r.hub.PushDevices(ctx, alice); len(list) != 1 || list[0].LastFailureAt.IsZero() || list[0].LastFailureStatus != http.StatusServiceUnavailable {
		t.Errorf("delivery history after failure = %+v", list)
	}
	// A client that disconnects while the test is sent does not turn a delivered push into a failure.
	clearCooldown()
	sink.setStatus("alice", http.StatusCreated)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.hub.SendTestNotification(canceled, alice, id); err != nil {
		t.Errorf("a canceled request failed the test notification: %v", err)
	}
	if list, _ := r.hub.PushDevices(ctx, alice); len(list) != 1 || list[0].LastSuccessAt.IsZero() || list[0].LastSuccessAt.Before(list[0].LastFailureAt) {
		t.Errorf("a canceled request was recorded as a failure: %+v", list)
	}
	// A gone device is removed by the test attempt too.
	clearCooldown()
	sink.setStatus("alice", http.StatusGone)
	if err := r.hub.SendTestNotification(ctx, alice, id); !errors.As(err, &failure) || failure.Status != http.StatusGone {
		t.Errorf("gone test notification = %v", err)
	}
	if list, _ := r.hub.PushDevices(ctx, alice); len(list) != 0 {
		t.Errorf("a gone device stayed: %+v", list)
	}
	// Re-add and remove by id.
	if err := r.store.SavePushSubscription(ctx, aliceSub); err != nil {
		t.Fatal(err)
	}
	devices, _ = r.hub.PushDevices(ctx, alice)
	if err := r.hub.RemovePushDevice(ctx, alice, devices[0].ID); err != nil {
		t.Fatalf("remove own device: %v", err)
	}
	if list, _ := r.hub.PushDevices(ctx, alice); len(list) != 0 {
		t.Errorf("device not removed: %+v", list)
	}
}

func TestTestNotificationsBoundConcurrentSends(t *testing.T) {
	r := newRig(t)
	alice := r.login("alice")
	sink := newPushSink(t)
	r.hub.pushClient = sink.server.Client()
	sink.subscribeOn(t, r.store, alice.ID, "a")
	sink.subscribeOn(t, r.store, alice.ID, "b")
	devices, err := r.hub.PushDevices(ctx, alice)
	if err != nil || len(devices) != 2 {
		t.Fatalf("devices = %+v %v", devices, err)
	}
	byEndpoint := map[string]string{}
	for _, d := range devices {
		byEndpoint[d.Endpoint] = d.ID
	}
	idA := byEndpoint[sink.server.URL+"/push/a"]
	idB := byEndpoint[sink.server.URL+"/push/b"]
	r.hub.testPushSlot = make(chan struct{}, 1)
	started, release := sink.block("a")
	done := make(chan error, 1)
	go func() { done <- r.hub.SendTestNotification(ctx, alice, idA) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("the first test notification never reached the sink")
	}
	// The single global slot is held by the blocked send: another device is refused without being contacted or cooled down.
	if err := r.hub.SendTestNotification(ctx, alice, idB); !errors.Is(err, ErrPushThrottled) {
		t.Errorf("a second concurrent test notification = %v, want ErrPushThrottled", err)
	}
	if err := r.hub.SendTestNotification(ctx, alice, idA); !errors.Is(err, ErrPushThrottled) {
		t.Errorf("a second test notification to the same device = %v, want ErrPushThrottled", err)
	}
	if sink.count("b") != 0 {
		t.Error("the refused concurrent test notification reached the sink")
	}
	release()
	if err := <-done; err != nil {
		t.Fatalf("first test notification: %v", err)
	}
	if err := r.hub.SendTestNotification(ctx, alice, idB); err != nil {
		t.Errorf("the other device after the slot freed: %v", err)
	}
}

func TestAGoneSubscriptionIsRemovedAndOtherErrorsKeepIt(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob, carol := r.login("alice"), r.login("bob"), r.login("carol")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	r.store.SetRole(ctx, id, carol.ID, rbac.User)
	web.SetAgent(agent("coder-1", "operator"))
	sink := newPushSink(t)
	r.hub.pushClient = sink.server.Client()
	var logs lockedBuffer
	r.hub.log = slog.New(slog.NewTextHandler(&logs, nil))
	sink.subscribeOn(t, r.store, alice.ID, "alice")
	sink.subscribeOn(t, r.store, bob.ID, "bob")
	sink.subscribeOn(t, r.store, carol.ID, "carol")
	sink.setStatus("alice", http.StatusGone)            // 410
	sink.setStatus("bob", http.StatusNotFound)          // 404
	sink.setStatus("carol", http.StatusTooManyRequests) // 429: keep

	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+alice.ID, "request", "m1"))
	sink.waitCount(t, "alice", 1)
	eventually(t, "alice's gone subscription removed", func() bool {
		subs, _ := r.store.PushSubscriptionsOfUser(ctx, alice.ID)
		return len(subs) == 0
	})
	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+bob.ID, "request", "m2"))
	sink.waitCount(t, "bob", 1)
	eventually(t, "bob's gone subscription removed", func() bool {
		subs, _ := r.store.PushSubscriptionsOfUser(ctx, bob.ID)
		return len(subs) == 0
	})
	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+carol.ID, "request", "m3"))
	sink.waitCount(t, "carol", 1)
	eventually(t, "carol's subscription kept with its failure status", func() bool {
		subs, _ := r.store.PushSubscriptionsOfUser(ctx, carol.ID)
		return len(subs) == 1 && !subs[0].LastFailureAt.IsZero() && subs[0].LastFailureStatus == http.StatusTooManyRequests
	})
	// 401 and 403 likely mean the hub's VAPID authorization was rejected (bad key, subject or clock): keep the subscription and
	// log it as a configuration problem, never delete every device because of one misconfiguration.
	dave, erin := r.login("dave"), r.login("erin")
	r.store.SetRole(ctx, id, dave.ID, rbac.User)
	r.store.SetRole(ctx, id, erin.ID, rbac.User)
	sink.subscribeOn(t, r.store, dave.ID, "dave")
	sink.subscribeOn(t, r.store, erin.ID, "erin")
	sink.setStatus("dave", http.StatusUnauthorized)
	sink.setStatus("erin", http.StatusForbidden)
	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+dave.ID, "request", "m4"))
	sink.waitCount(t, "dave", 1)
	web.PushEvent(messageEvent("coder-1", "agent:"+fake.IDOf("coder-1"), "user:"+erin.ID, "request", "m5"))
	sink.waitCount(t, "erin", 1)
	time.Sleep(100 * time.Millisecond)
	eventually(t, "401 and 403 recorded as failures and kept", func() bool {
		d, _ := r.store.PushSubscriptionsOfUser(ctx, dave.ID)
		e, _ := r.store.PushSubscriptionsOfUser(ctx, erin.ID)
		return len(d) == 1 && len(e) == 1 && d[0].LastFailureStatus == http.StatusUnauthorized && e[0].LastFailureStatus == http.StatusForbidden
	})
	if got := logs.String(); !strings.Contains(got, "VAPID") || !strings.Contains(got, "status=401") || !strings.Contains(got, "status=403") {
		t.Errorf("401/403 were not logged as a VAPID problem: %s", got)
	}
	// A disabled approver is not pushed a pending job.
	sink.setStatus("carol", 0)
	r.store.SetRole(ctx, id, carol.ID, rbac.Admin)
	if _, _, err := r.store.SetDisabled(ctx, carol.ID, true); err != nil {
		t.Fatal(err)
	}
	web.PushEvent(jobEvent("job.request", "j1", "coder-1", "agent:"+fake.IDOf("coder-1"), hublink.JobPending, ""))
	time.Sleep(100 * time.Millisecond)
	if sink.count("carol") != 1 {
		t.Errorf("a disabled approver was pushed")
	}
}
