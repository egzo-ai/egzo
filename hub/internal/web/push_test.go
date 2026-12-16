package web_test

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

func TestTheManifestIconsAndServiceWorkerAreServedWithoutASession(t *testing.T) {
	r := newRig(t)
	get := func(path string) (*http.Response, []byte) {
		t.Helper()
		resp, err := http.Get(r.server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, data
	}
	// index.html links the manifest and theme colour.
	_, page := get("/")
	for _, want := range []string{`rel="manifest"`, `href="/manifest.webmanifest"`, `name="theme-color"`, `content="#000000"`} {
		if !strings.Contains(string(page), want) {
			t.Errorf("index.html does not have %s", want)
		}
	}
	resp, data := get("/manifest.webmanifest")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("manifest = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("the manifest is cached for good: %q", resp.Header.Get("Cache-Control"))
	}
	var manifest struct {
		Name            string `json:"name"`
		ShortName       string `json:"short_name"`
		Display         string `json:"display"`
		StartURL        string `json:"start_url"`
		Scope           string `json:"scope"`
		ThemeColor      string `json:"theme_color"`
		BackgroundColor string `json:"background_color"`
		Icons           []struct {
			Src     string `json:"src"`
			Sizes   string `json:"sizes"`
			Type    string `json:"type"`
			Purpose string `json:"purpose"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("manifest is not JSON: %v", err)
	}
	if manifest.Name == "" || manifest.ShortName == "" || manifest.Display != "standalone" || manifest.StartURL != "/" || manifest.Scope != "/" ||
		manifest.ThemeColor != "#000000" || manifest.BackgroundColor != "#000000" {
		t.Errorf("manifest = %+v", manifest)
	}
	seen := map[string]bool{}
	for _, icon := range manifest.Icons {
		seen[icon.Sizes+"/"+icon.Purpose] = true
		if icon.Type != "image/png" || !strings.HasPrefix(icon.Src, "/") {
			t.Errorf("icon = %+v", icon)
		}
		ir, bytes := get(icon.Src)
		if ir.StatusCode != http.StatusOK || ir.Header.Get("Content-Type") != "image/png" || len(bytes) < 8 || string(bytes[:8]) != "\x89PNG\r\n\x1a\n" {
			t.Errorf("icon %s = %d %q (%d bytes)", icon.Src, ir.StatusCode, ir.Header.Get("Content-Type"), len(bytes))
		}
	}
	for _, want := range []string{"192x192/any", "512x512/any", "512x512/maskable"} {
		if !seen[want] {
			t.Errorf("manifest lacks the %s icon: %v", want, seen)
		}
	}
	// The service worker is at the root, served without a session and never cached for good.
	sw, script := get("/sw.js")
	if sw.StatusCode != http.StatusOK || !strings.HasPrefix(sw.Header.Get("Content-Type"), "text/javascript") || sw.Header.Get("Service-Worker-Allowed") != "/" {
		t.Errorf("sw.js = %d %q %q", sw.StatusCode, sw.Header.Get("Content-Type"), sw.Header.Get("Service-Worker-Allowed"))
	}
	if strings.Contains(sw.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("sw.js cache = %q", sw.Header.Get("Cache-Control"))
	}
	if !strings.Contains(string(script), "showNotification") || !strings.Contains(string(script), "/assets/") || !strings.Contains(string(script), "caches.open") {
		t.Errorf("sw.js is not the app-shell service worker")
	}
	// A missing hashed asset is a 404, not index.html: the service worker must never cache HTML as an asset.
	if missing, body := get("/assets/missing-1234.js"); missing.StatusCode != http.StatusNotFound || strings.Contains(string(body), "<title>egzo hub</title>") {
		t.Errorf("a missing asset = %d %q", missing.StatusCode, body)
	}
	// The push endpoints need a session.
	if code, body := r.browser().get("/me/push"); code != http.StatusUnauthorized || body["code"] != "unauthorized" {
		t.Errorf("GET /me/push signed out = %d %v", code, body)
	}
}

func testPushSubscription(t *testing.T, endpoint string) map[string]any {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"endpoint": endpoint,
		"keys": map[string]string{
			"p256dh": base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
			"auth":   base64.RawURLEncoding.EncodeToString(auth),
		},
	}
}

func TestPushSubscriptionsAreOptedInPerUserAndRemovedAtSignOut(t *testing.T) {
	r := newRig(t)
	admin := r.browser()
	admin.signIn("admin")
	code, opts := admin.get("/me/push")
	if code != http.StatusOK || opts["subscriptions"] != float64(0) {
		t.Fatalf("push options = %d %v", code, opts)
	}
	publicKey, _ := opts["publicKey"].(string)
	if raw, err := base64.RawURLEncoding.DecodeString(publicKey); err != nil || len(raw) != 65 || raw[0] != 4 {
		t.Fatalf("VAPID public key = %q %v", publicKey, err)
	}
	// The same key is given on every call, and is never a private key.
	if _, again := admin.get("/me/push"); again["publicKey"] != publicKey {
		t.Errorf("the VAPID key changed: %v", again)
	}

	if code, _ := admin.post("/me/push", map[string]any{"endpoint": "http://push.example.net/x"}); code != http.StatusBadRequest {
		t.Errorf("an http push endpoint = %d", code)
	}
	if code, _ := admin.post("/me/push", map[string]any{"endpoint": "https://push.example.net/x", "keys": map[string]string{"p256dh": "bad", "auth": "bad"}}); code != http.StatusBadRequest {
		t.Errorf("bad keys = %d", code)
	}
	if code, _ := admin.post("/me/push", map[string]any{"endpoint": "http://127.0.0.1:9000/push/1"}); code != http.StatusBadRequest {
		t.Errorf("a loopback http push endpoint = %d", code)
	}
	endpoint := "https://push.example.net/sub/1"
	if code, out := admin.post("/me/push", testPushSubscription(t, endpoint)); code != http.StatusOK || out["ok"] != true {
		t.Fatalf("subscribe = %d %v", code, out)
	}
	if _, opts := admin.get("/me/push"); opts["subscriptions"] != float64(1) {
		t.Errorf("after subscribing: %v", opts)
	}
	if _, out := admin.post("/me/push/status", map[string]string{"endpoint": endpoint}); out["ownership"] != "me" {
		t.Errorf("for the subscribed browser: %v", out)
	}
	if _, out := admin.post("/me/push/status", map[string]string{"endpoint": "https://push.example.net/unknown"}); out["ownership"] != "none" {
		t.Errorf("an unknown endpoint: %v", out)
	}
	// Subscriptions are one user's: another user's options count none of them, and the browser belongs to "other".
	alice := r.browser()
	alice.signIn("alice")
	if _, opts := alice.get("/me/push"); opts["subscriptions"] != float64(0) {
		t.Errorf("alice sees admin's subscription: %v", opts)
	}
	if _, out := alice.post("/me/push/status", map[string]string{"endpoint": endpoint}); out["ownership"] != "other" {
		t.Errorf("alice's status for admin's endpoint: %v", out)
	}
	if _, out := admin.post("/me/push/status", map[string]string{"endpoint": endpoint}); out["ownership"] != "me" {
		t.Errorf("reading as alice moved or hid admin's subscription: %v", out)
	}
	// DELETE removes only this user's subscription.
	endpoint2 := "https://push.example.net/sub/2"
	admin.post("/me/push", testPushSubscription(t, endpoint2))
	if code, _ := admin.call("DELETE", "/me/push", map[string]string{"endpoint": endpoint2}); code != http.StatusOK {
		t.Errorf("unsubscribe = %d", code)
	}
	if _, opts := admin.get("/me/push"); opts["subscriptions"] != float64(1) {
		t.Errorf("after unsubscribing one: %v", opts)
	}
	// Signing out with the browser's endpoint removes it.
	if code, _ := admin.post("/logout", map[string]string{"endpoint": endpoint}); code != http.StatusOK {
		t.Errorf("logout = %d", code)
	}
	if code, _ := admin.get("/session"); code != http.StatusUnauthorized {
		t.Errorf("after logout = %d", code)
	}
	again := r.browser()
	again.signIn("admin")
	if _, opts := again.get("/me/push"); opts["subscriptions"] != float64(0) {
		t.Errorf("a subscription survived sign-out: %v", opts)
	}
	if _, out := again.post("/me/push/status", map[string]string{"endpoint": endpoint}); out["ownership"] != "none" {
		t.Errorf("the browser is still known after sign-out: %v", out)
	}
}

func TestTheDevicesAPIListDeleteAndTestNotifications(t *testing.T) {
	var hits atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusCreated)
	sink := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(int(status.Load()))
	}))
	defer sink.Close()
	r := newRigWith(t, []func(*rig){func(r *rig) { r.pushClient = sink.Client() }})
	admin := r.browser()
	admin.signIn("admin")
	admin.userAgent = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36"
	ep1 := sink.URL + "/push/a"
	if code, out := admin.post("/me/push", testPushSubscription(t, ep1)); code != http.StatusOK {
		t.Fatalf("subscribe device 1 = %d %v", code, out)
	}
	admin.userAgent = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Mobile/15E148 Safari/604.1"
	ep2 := sink.URL + "/push/b"
	if code, out := admin.post("/me/push", testPushSubscription(t, ep2)); code != http.StatusOK {
		t.Fatalf("subscribe device 2 = %d %v", code, out)
	}
	code, out := admin.post("/me/push/devices", map[string]string{"endpoint": ep1})
	if code != http.StatusOK {
		t.Fatalf("devices = %d %v", code, out)
	}
	devices := list(out, "devices")
	if len(devices) != 2 {
		t.Fatalf("devices = %v", out)
	}
	byName := map[string]map[string]any{}
	for _, d := range devices {
		name, _ := d["name"].(string)
		byName[name] = d
		if d["id"] == "" || d["subscribedAt"] == "" || d["thisBrowser"] != (d["name"] == "Chrome on Android") {
			t.Errorf("device = %v", d)
		}
	}
	if byName["Chrome on Android"] == nil || byName["Safari on iPhone"] == nil {
		t.Fatalf("device names = %v", byName)
	}

	// Another user sees none of them and cannot delete or test them.
	alice := r.browser()
	alice.signIn("alice")
	if _, out := alice.get("/me/push/devices"); len(list(out, "devices")) != 0 {
		t.Errorf("alice sees admin's devices: %v", out)
	}
	id1, _ := byName["Chrome on Android"]["id"].(string)
	id2, _ := byName["Safari on iPhone"]["id"].(string)
	if code, _ := alice.post("/me/push/devices/"+id1+"/test", nil); code != http.StatusNotFound {
		t.Errorf("alice testing admin's device = %d", code)
	}
	if code, _ := alice.del("/me/push/devices/" + id1); code != http.StatusNotFound {
		t.Errorf("alice deleting admin's device = %d", code)
	}
	if hits.Load() != 0 {
		t.Errorf("a refused test notification still sent %d pushes", hits.Load())
	}

	// Send a test notification to one device; the delivery is recorded.
	if code, out := admin.post("/me/push/devices/"+id1+"/test", nil); code != http.StatusOK || out["ok"] != true {
		t.Fatalf("test notification = %d %v", code, out)
	}
	if hits.Load() != 1 {
		t.Errorf("test notification hits = %d", hits.Load())
	}
	_, out = admin.get("/me/push/devices")
	for _, d := range list(out, "devices") {
		if d["id"] == id1 && d["lastSuccessAt"] == nil {
			t.Errorf("delivery not recorded: %v", d)
		}
	}
	// A second test notification to the same device within 10 s is refused with 429.
	if code, out := admin.post("/me/push/devices/"+id1+"/test", nil); code != http.StatusTooManyRequests || out["code"] != "too_many" {
		t.Errorf("immediate second test notification = %d %v", code, out)
	}
	// A refusal on the other device is a 502 push_failed and records the status.
	status.Store(http.StatusServiceUnavailable)
	if code, out := admin.post("/me/push/devices/"+id2+"/test", nil); code != http.StatusBadGateway || out["code"] != "push_failed" {
		t.Errorf("refused test notification = %d %v", code, out)
	}
	_, out = admin.get("/me/push/devices")
	for _, d := range list(out, "devices") {
		if d["id"] == id2 && (d["lastFailureAt"] == nil || d["lastFailureStatus"] != float64(http.StatusServiceUnavailable)) {
			t.Errorf("failure not recorded: %v", d)
		}
	}

	// Delete one device by id; only your own, once.
	if code, out := admin.del("/me/push/devices/" + id2); code != http.StatusOK || out["ok"] != true {
		t.Fatalf("delete = %d %v", code, out)
	}
	if _, out := admin.get("/me/push/devices"); len(list(out, "devices")) != 1 {
		t.Errorf("after deleting one: %v", out)
	}
	if code, _ := admin.del("/me/push/devices/" + id2); code != http.StatusNotFound {
		t.Errorf("deleting a deleted device = %d", code)
	}
}

func TestPushStatusIsOnlyInTheStaffViews(t *testing.T) {
	r := newRig(t)
	r.link("web")
	id := r.id("web")
	admin := r.browser()
	admin.signIn("admin")
	alice := r.browser()
	alice.signIn("alice")
	bob := r.browser()
	bob.signIn("bob")
	carol := r.browser()
	carol.signIn("carol")
	for user, role := range map[string]rbac.Role{"alice": rbac.User, "bob": rbac.Admin, "carol": rbac.Owner} {
		if err := r.store.SetRole(ctx, id, r.userID(user), role); err != nil {
			t.Fatal(err)
		}
	}
	// alice and carol have two and one devices; bob one; admin none.
	for _, sub := range []struct {
		user, endpoint string
	}{
		{"alice", "https://push.example.net/a1"}, {"alice", "https://push.example.net/a2"},
		{"bob", "https://push.example.net/b1"}, {"carol", "https://push.example.net/c1"},
	} {
		if err := r.store.SavePushSubscription(ctx, store.PushSubscription{
			Endpoint: sub.endpoint, UserID: r.userID(sub.user), P256dh: "p", Auth: "a",
			UserAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:134.0) Gecko/20100101 Firefox/134.0",
		}); err != nil {
			t.Fatal(err)
		}
	}
	_, out := admin.get("/users")
	rows := list(out, "users")
	want := map[string]float64{"admin": 0, "alice": 2, "bob": 1, "carol": 1}
	for _, row := range rows {
		name, _ := at(json_(row), "username").(string)
		if row["pushDevices"] != want[name] {
			t.Errorf("%s's pushDevices in users = %v, want %v", name, row["pushDevices"], want[name])
		}
	}
	// An owner who is not an operator sees the counts on project Members; a project admin who is not an owner gets 403.
	_, members := carol.get("/p/" + id + "/members")
	if code, _ := carol.get("/users"); code != http.StatusForbidden {
		t.Errorf("an owner who is not an operator listing users = %d", code)
	}
	membersRows := list(members, "members")
	if len(membersRows) != 4 {
		t.Fatalf("members = %v", members)
	}
	for _, m := range membersRows {
		name, _ := at(json_(m), "user", "username").(string)
		if m["pushDevices"] != want[name] {
			t.Errorf("%s's pushDevices in members = %v, want %v", name, m["pushDevices"], want[name])
		}
	}
	if code, body := bob.get("/p/" + id + "/members"); code != http.StatusForbidden || body["code"] != "forbidden" || body["pushDevices"] != nil {
		t.Errorf("a project admin who is not owner reading members = %d %v", code, body)
	}
	// A plain member gets neither JSON; the refusal body has no push status.
	if code, body := alice.get("/users"); code != http.StatusForbidden || body["code"] != "forbidden" {
		t.Errorf("a plain user listing users = %d %v", code, body)
	}
	if code, body := alice.get("/p/" + id + "/members"); code != http.StatusForbidden || body["code"] != "forbidden" || body["pushDevices"] != nil {
		t.Errorf("a plain user reading members = %d %v", code, body)
	}
}

func TestTheStoredUserAgentIsTruncated(t *testing.T) {
	r := newRig(t)
	admin := r.browser()
	admin.signIn("admin")
	admin.userAgent = strings.Repeat("A", 600)
	endpoint := "https://push.example.net/long-ua"
	if code, out := admin.post("/me/push", testPushSubscription(t, endpoint)); code != http.StatusOK {
		t.Fatalf("subscribe = %d %v", code, out)
	}
	subs, err := r.store.PushSubscriptionsOfUser(ctx, r.userID("admin"))
	if err != nil || len(subs) != 1 || len(subs[0].UserAgent) != 512 {
		t.Fatalf("stored user agent = %d bytes %v", len(subs[0].UserAgent), err)
	}
}
