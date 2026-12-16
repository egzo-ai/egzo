package web_test

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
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
