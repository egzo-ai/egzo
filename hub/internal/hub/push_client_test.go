package hub

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/push"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

func testSubscription(t *testing.T, endpoint string) push.Subscription {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	return push.Subscription{
		Endpoint: endpoint,
		P256dh:   base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(auth),
	}
}

func testVAPID(t *testing.T) *push.VAPID {
	t.Helper()
	keys, err := push.GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	v, err := push.NewVAPID(keys)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPublicPushIPRefusesNonPublicAddresses(t *testing.T) {
	for _, text := range []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "100.64.0.1", "169.254.169.254", "0.0.0.0",
		"224.0.0.1", "::1", "fc00::1", "fd12::1", "fe80::1", "ff02::1", "::", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"::ffff:169.254.169.254",
	} {
		ip := netip.MustParseAddr(text)
		if publicPushIP(ip) {
			t.Errorf("%s is not public, but was allowed", text)
		}
	}
	for _, text := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if ip := netip.MustParseAddr(text); !publicPushIP(ip) {
			t.Errorf("%s is public, but was refused", text)
		}
	}
}

func TestPushClientRefusesPrivateEndpointsAndRedirects(t *testing.T) {
	ctx := context.Background()
	vapid := testVAPID(t)
	payload := []byte(`{"url":"/inbox"}`)

	// A proxy that would record any request sent through it: none may be, because the endpoint address is checked first.
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	proxyURL, _ := url.Parse(proxy.URL)
	proxied := newPushClientWith(func(*http.Request) (*url.URL, error) { return proxyURL, nil }, func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	})
	for _, endpoint := range []string{
		"https://127.0.0.1/push/1",
		"https://10.1.2.3/push/1",
		"https://169.254.169.254/latest/meta-data/",
		"https://[::1]/push/1",
		"https://push.internal.test/push/1", // resolves to 127.0.0.1
	} {
		sub := testSubscription(t, endpoint)
		if _, err := push.Send(ctx, proxied, sub, payload, time.Minute, vapid, "https://hub.example.test"); err == nil {
			t.Errorf("%s was sent through the proxy", endpoint)
		}
	}
	if hits := proxyHits.Load(); hits != 0 {
		t.Errorf("the proxy received %d requests for private endpoints", hits)
	}

	// A direct connection to loopback is refused by the dialer's Control hook, before the TLS handshake reaches the server.
	var loopbackHits atomic.Int32
	loopback := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		loopbackHits.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer loopback.Close()
	direct := newPushClientWith(nil, nil)
	sub := testSubscription(t, loopback.URL+"/push/1")
	if _, err := push.Send(ctx, direct, sub, payload, time.Minute, vapid, "https://hub.example.test"); err == nil {
		t.Error("a push to loopback was accepted")
	}
	if hits := loopbackHits.Load(); hits != 0 {
		t.Errorf("the loopback server received %d requests", hits)
	}

	// Redirects are never followed, even to a private address.
	var redirectHits atomic.Int32
	client := newPushClient()
	client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		redirectHits.Add(1)
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": {"https://10.0.0.1/secret"}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    req,
		}, nil
	})
	status, err := push.Send(ctx, client, sub, payload, time.Minute, vapid, "https://hub.example.test")
	if err != nil {
		t.Fatalf("redirect send: %v", err)
	}
	if status != http.StatusFound {
		t.Errorf("redirect status = %d, want the 302 itself", status)
	}
	if hits := redirectHits.Load(); hits != 1 {
		t.Errorf("the client followed a redirect: %d requests", hits)
	}
}

func TestPushClientBehindProxyDialsTheProxyAndStillRefusesPrivateTargets(t *testing.T) {
	ctx := context.Background()
	vapid := testVAPID(t)
	payload := []byte(`{"url":"/inbox"}`)
	var mu sync.Mutex
	var connects []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		connects = append(connects, r.Method+" "+r.Host)
		mu.Unlock()
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusOK) // the tunnel opens; the test does not speak TLS, so the client's handshake fails after CONNECT
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	proxyURL, _ := url.Parse(proxy.URL)
	proxyFunc := func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	tookProxy := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := append([]string(nil), connects...)
		connects = nil
		return out
	}
	noDNS := func(context.Context, string) ([]net.IPAddr, error) {
		return nil, errors.New("no local DNS")
	}
	resolvesTo := func(ip string) lookupIPFunc {
		return func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
		}
	}

	// The proxy is on 127.0.0.1 (a private address): dialing it is allowed, and a public-looking name reaches it even when local DNS
	// cannot resolve the name (the proxy resolves it).
	client := newPushClientWith(proxyFunc, noDNS)
	sub := testSubscription(t, "https://push.example.test/push/1")
	if _, err := push.Send(ctx, client, sub, payload, time.Minute, vapid, "https://hub.example.test"); err == nil {
		t.Log("the fake proxy does no TLS: a send error after CONNECT is expected")
	}
	if got := tookProxy(); len(got) != 1 || got[0] != "CONNECT push.example.test:443" {
		t.Fatalf("the proxy received %v, want one CONNECT to push.example.test:443", got)
	}

	// A private IP literal, a local name, or a name resolving locally to a private address is refused before the proxy is contacted.
	for _, tc := range []struct {
		endpoint string
		lookup   lookupIPFunc
	}{
		{"https://10.1.2.3/push/1", noDNS},
		{"https://127.0.0.1/push/1", noDNS},
		{"https://169.254.169.254/latest/meta-data/", noDNS},
		{"https://[::1]/push/1", noDNS},
		{"https://localhost/push/1", noDNS},
		{"https://push.local/push/1", noDNS},
		{"https://push.internal.test/push/1", resolvesTo("10.0.0.5")},
	} {
		c := newPushClientWith(proxyFunc, tc.lookup)
		s := testSubscription(t, tc.endpoint)
		if _, err := push.Send(ctx, c, s, payload, time.Minute, vapid, "https://hub.example.test"); err == nil {
			t.Errorf("%s was sent through the proxy", tc.endpoint)
		}
		if got := tookProxy(); len(got) != 0 {
			t.Errorf("%s reached the proxy: %v", tc.endpoint, got)
		}
	}

	// With no proxy, direct dialing still refuses loopback at dial time.
	hit := false
	loopback := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(http.StatusCreated)
	}))
	defer loopback.Close()
	direct := newPushClientWith(nil, nil)
	if _, err := push.Send(ctx, direct, testSubscription(t, loopback.URL+"/push/1"), payload, time.Minute, vapid, "https://hub.example.test"); err == nil {
		t.Error("a direct push to loopback was accepted")
	}
	if hit {
		t.Error("the direct loopback server was contacted")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPushFailureLogsOnlyTheEndpointHost(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice := r.login("alice")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	web.SetAgent(agent("coder-1", "operator"))
	const secretPath = "/push/secret-capability-token"
	endpoint := "https://push.example.net" + secretPath
	sub := testSubscription(t, endpoint)
	if err := r.store.SavePushSubscription(ctx, store.PushSubscription{Endpoint: endpoint, UserID: alice.ID, P256dh: sub.P256dh, Auth: sub.Auth}); err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	r.hub.log = slog.New(slog.NewTextHandler(&logs, nil))
	r.hub.pushClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed")
	})}
	web.PushEvent(messageEvent("coder-1", "agent:coder-1", "user:"+alice.ID, "request", "m1"))
	eventually(t, "the delivery failure log", func() bool { return strings.Contains(logs.String(), "delivery failed") })
	got := logs.String()
	if strings.Contains(got, secretPath) || strings.Contains(got, "secret-capability-token") {
		t.Errorf("the log holds the endpoint URL: %s", got)
	}
	if !strings.Contains(got, "host=push.example.net") {
		t.Errorf("the log does not name the endpoint's host: %s", got)
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
