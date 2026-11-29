// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// provider is a token endpoint: it answers refreshes with what answer says, and counts them (and how each was encoded).
type provider struct {
	answer   func(form url.Values) (int, string)
	refreshs []url.Values
	asJSON   []bool
}

func (p *provider) refresh(_ context.Context, _ string, _ OAuth, form url.Values, asJSON bool) (*http.Response, error) {
	p.refreshs, p.asJSON = append(p.refreshs, form), append(p.asJSON, asJSON)
	status, body := p.answer(form)
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func jwtWith(claims string) string {
	encode := base64.RawURLEncoding.EncodeToString
	return encode([]byte(`{"alg":"RS256"}`)) + "." + encode([]byte(claims)) + ".c2lnbmF0dXJl"
}

// openSignIns are the sign-ins of a store opened with a key, in a directory of their own.
func openSignIns(t *testing.T, dir string, p *provider) *signIns {
	t.Helper()
	store := openStore(t, dir)
	if _, err := store.Unlock(sealKeysFor(t, "one")); err != nil {
		t.Fatal(err)
	}
	s := newSignIns(store)
	s.refresh = p.refresh
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAStandInKeepsTheClaimsOfAJWTAndIsRecognizedWithoutItsSignIn(t *testing.T) {
	real := jwtWith(`{"sub":"u","exp":2000000000}`)
	stand := standIn(real)
	if stand == real || !isStandIn(stand) || isStandIn(real) {
		t.Fatalf("stand-in %q of %q", stand, real)
	}
	if strings.Join(strings.Split(stand, ".")[:2], ".") != strings.Join(strings.Split(real, ".")[:2], ".") {
		t.Error("the stand-in of a JWT lost its header or claims")
	}
	if opaque := standIn("rt_opaque"); !isStandIn(opaque) || strings.Contains(opaque, "rt_opaque") {
		t.Errorf("opaque stand-in %q", opaque)
	}
	if isStandIn("someone-elses-token") || isStandIn("a.b.c") {
		t.Error("a token the proxy did not make was taken for a stand-in")
	}
}

func TestACapturedSignInSwapsItsStandInsRenewsAheadOfExpiryAndIsSealed(t *testing.T) {
	dir := t.TempDir()
	p := &provider{answer: func(url.Values) (int, string) {
		return 200, `{"access_token":"` + jwtWith(`{"sub":"u","n":2}`) + `","refresh_token":"rt-2","expires_in":3600}`
	}}
	s := openSignIns(t, dir, p)
	now := time.Now()
	s.now = func() time.Time { return now }
	held, err := s.capture("idp", "app_x", false, tokens{Access: jwtWith(`{"sub":"u","n":1}`), Refresh: "rt-1", ExpiresIn: 3600})
	if err != nil {
		t.Fatal(err)
	}
	if !isStandIn(held.Access) || !isStandIn(held.Refresh) || held.Refresh == "rt-1" {
		t.Fatalf("the client got %+v", held)
	}
	oauth := OAuth{TokenURL: "https://idp.example/oauth/token"}
	if real, err := s.access(context.Background(), "idp", oauth, held.Access); err != nil || real != jwtWith(`{"sub":"u","n":1}`) {
		t.Fatalf("access = %q, %v", real, err)
	}
	if _, err := s.access(context.Background(), "idp", oauth, standIn("other")); !errors.Is(err, errNoSignIn) {
		t.Errorf("an unknown stand-in: %v", err)
	}

	now = now.Add(56 * time.Minute) // inside the renewal window
	s.renewDue(context.Background(), map[string]OAuth{"idp": oauth})
	if len(p.refreshs) != 1 || p.refreshs[0].Get("refresh_token") != "rt-1" || p.refreshs[0].Get("client_id") != "app_x" {
		t.Fatalf("renewals = %v", p.refreshs)
	}
	if real, _ := s.access(context.Background(), "idp", oauth, held.Access); real != jwtWith(`{"sub":"u","n":2}`) {
		t.Error("an older stand-in does not get the renewed token")
	}
	for _, entry := range mustReadDir(t, dir) {
		data, _ := os.ReadFile(dir + "/" + entry)
		if strings.Contains(string(data), "rt-2") || strings.Contains(string(data), "rt-1") {
			t.Errorf("%s holds a token in clear", entry)
		}
	}
	reopened := openSignIns(t, dir, p)
	reopened.now = s.now
	if real, err := reopened.access(context.Background(), "idp", oauth, held.Access); err != nil || real != jwtWith(`{"sub":"u","n":2}`) {
		t.Errorf("after a restart: %q, %v", real, err)
	}
	if reopened.byName["idp"].Refresh != "rt-2" {
		t.Error("the rotated refresh token was not the one kept")
	}
}

func TestAProviderThatRefusesEndsTheSignInAndAnErrorKeepsIt(t *testing.T) {
	status, body := 500, `{"error":"server_error"}`
	p := &provider{answer: func(url.Values) (int, string) { return status, body }}
	s := openSignIns(t, t.TempDir(), p)
	held, _ := s.capture("idp", "", false, tokens{Access: "at", Refresh: "rt", ExpiresIn: 1})
	now := time.Now().Add(time.Hour)
	s.now = func() time.Time { return now }
	oauth := OAuth{TokenURL: "https://idp.example/oauth/token"}
	s.renewDue(context.Background(), map[string]OAuth{"idp": oauth})
	if s.status("idp").State != "live" {
		t.Fatal("a server error ended the sign-in")
	}
	status, body = 400, `{"error":"invalid_grant","error_description":"refresh_token_reused"}`
	now = now.Add(time.Minute)
	if _, err := s.refreshFor(context.Background(), "idp", oauth, held.Refresh); !errors.Is(err, errNoSignIn) {
		t.Fatalf("refresh of a refused chain: %v", err)
	}
	if status := s.status("idp"); status.State != "ended" || status.Ended == "" {
		t.Errorf("status = %+v", status)
	}
	if _, err := s.access(context.Background(), "idp", oauth, held.Access); !errors.Is(err, errNoSignIn) {
		t.Errorf("the stand-in of an ended sign-in: %v", err)
	}
}

func TestTheTokenEndpointAnswersARefreshItselfAndNeverSendsAStandInUpstream(t *testing.T) {
	var upstream []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		upstream = append(upstream, string(data))
		io.WriteString(w, `{"access_token":"at-real","refresh_token":"rt-real","id_token":"`+jwtWith(`{"email":"e"}`)+`","expires_in":3600,"scope":"openid"}`)
	}))
	defer backend.Close()
	server := NewServer(mustCA(t), NewAudit(io.Discard))
	server.Transport = rewriteTo(backend.URL)
	server.signIns = openSignIns(t, t.TempDir(), &provider{answer: func(url.Values) (int, string) { return 500, "" }})
	oauth := OAuth{TokenURL: "https://idp.example/oauth/token"}
	post := func(body, contentType string) map[string]any {
		r := httptest.NewRequest("POST", "https://idp.example/oauth/token", strings.NewReader(body))
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		server.serveToken(w, r, "idp", oauth)
		var answer map[string]any
		json.Unmarshal(w.Body.Bytes(), &answer)
		return answer
	}

	signedIn := post("grant_type=authorization_code&code=c&client_id=app", "application/x-www-form-urlencoded")
	if len(upstream) != 1 || signedIn["access_token"] == "at-real" || !isStandIn(signedIn["access_token"].(string)) || signedIn["scope"] != "openid" {
		t.Fatalf("the exchange: %v (upstream %v)", signedIn, upstream)
	}
	refreshed := post(`{"grant_type":"refresh_token","refresh_token":"`+signedIn["refresh_token"].(string)+`"}`, "application/json")
	if len(upstream) != 1 || refreshed["access_token"] != signedIn["access_token"] {
		t.Errorf("a refresh with a stand-in went upstream, or changed the stand-ins: %v", refreshed)
	}
	refused := post("grant_type=urn:ietf:params:oauth:grant-type:token-exchange&subject_token="+signedIn["refresh_token"].(string), "application/x-www-form-urlencoded")
	if refused["error"] != "invalid_grant" || len(upstream) != 1 {
		t.Errorf("a stand-in in another grant: %v", refused)
	}
}

// Claude Code's sign-in: JSON requests, and an answer whose scope it reads on every refresh (it keeps a refresh only if
// the scope has user:inference).
func TestEveryAnswerRepeatsWhatTheProviderSaidAndTheProxyRenewsAsTheClientAsked(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"access_token":"sk-ant-oat01-real","refresh_token":"sk-ant-ort01-real","expires_in":3600,"token_type":"Bearer",`+
			`"scope":"user:inference user:profile","account":{"uuid":"a-1"}}`)
	}))
	defer backend.Close()
	p := &provider{answer: func(url.Values) (int, string) {
		return 200, `{"access_token":"sk-ant-oat01-real-2","refresh_token":"sk-ant-ort01-real-2","expires_in":3600,"organization":{"uuid":"o-1"}}`
	}}
	server := NewServer(mustCA(t), NewAudit(io.Discard))
	server.Transport = rewriteTo(backend.URL)
	server.signIns = openSignIns(t, t.TempDir(), p)
	now := time.Now()
	server.signIns.now = func() time.Time { return now }
	oauth := OAuth{TokenURL: "https://platform.example/v1/oauth/token"}
	post := func(body string) map[string]any {
		r := httptest.NewRequest("POST", oauth.TokenURL, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		server.serveToken(w, r, "claude", oauth)
		var answer map[string]any
		json.Unmarshal(w.Body.Bytes(), &answer)
		return answer
	}

	signedIn := post(`{"grant_type":"authorization_code","code":"c","client_id":"app"}`)
	refresh := fmt.Sprint(signedIn["refresh_token"])
	refreshed := post(`{"grant_type":"refresh_token","refresh_token":"` + refresh + `","client_id":"app"}`)
	if refreshed["scope"] != "user:inference user:profile" || fmt.Sprint(refreshed["account"]) != "map[uuid:a-1]" || refreshed["token_type"] != "Bearer" {
		t.Fatalf("a refresh the proxy answered: %v", refreshed)
	}

	now = now.Add(56 * time.Minute) // the proxy renews, and the provider's answer has no scope
	server.signIns.renewDue(context.Background(), map[string]OAuth{"claude": oauth})
	if len(p.asJSON) != 1 || !p.asJSON[0] {
		t.Fatalf("the renewal was not sent as JSON, as the client sends it: %v", p.asJSON)
	}
	renewed := post(`{"grant_type":"refresh_token","refresh_token":"` + refresh + `","client_id":"app"}`)
	if renewed["scope"] != "user:inference user:profile" || fmt.Sprint(renewed["organization"]) != "map[uuid:o-1]" || renewed["access_token"] == refreshed["access_token"] {
		t.Errorf("after a renewal: %v", renewed)
	}
	for _, answer := range []map[string]any{signedIn, refreshed, renewed} {
		if text, _ := json.Marshal(answer); strings.Contains(string(text), "real") {
			t.Errorf("a real token reached the client: %s", text)
		}
	}
}

func TestACompressedAnswerIsReadAndOneThatCannotBeReadNeverReachesTheClient(t *testing.T) {
	garbled := false
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := `{"access_token":"at-real","refresh_token":"rt-real","expires_in":3600,"scope":"user:inference"}`
		if garbled {
			io.WriteString(w, "not json at-real rt-real")
			return
		}
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			io.WriteString(w, answer)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		io.WriteString(compressed, answer)
		compressed.Close()
	}))
	defer backend.Close()
	server := NewServer(mustCA(t), NewAudit(io.Discard))
	server.Transport = rewriteTo(backend.URL)
	server.signIns = openSignIns(t, t.TempDir(), &provider{answer: func(url.Values) (int, string) { return 500, "" }})
	exchange := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "https://idp.example/oauth/token", strings.NewReader(`{"grant_type":"authorization_code","code":"c"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept-Encoding", "gzip, compress, deflate, br") // what Claude Code's HTTP client asks for
		w := httptest.NewRecorder()
		server.serveToken(w, r, "idp", OAuth{TokenURL: "https://idp.example/oauth/token"})
		return w
	}

	w := exchange()
	var answer map[string]any
	if json.Unmarshal(w.Body.Bytes(), &answer) != nil || !isStandIn(fmt.Sprint(answer["access_token"])) || w.Header().Get("Content-Encoding") != "" {
		t.Fatalf("a compressed answer: %d %q %v", w.Code, w.Body.String(), w.Header())
	}

	garbled = true
	server.signIns = openSignIns(t, t.TempDir(), &provider{answer: func(url.Values) (int, string) { return 500, "" }}) // not signed in
	if w = exchange(); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "real") {
		t.Errorf("an answer the proxy cannot read: %d %q", w.Code, w.Body.String())
	}
}

func TestACompressedTokenRequestIsRefusedWith415AndTheCodingsAccepted(t *testing.T) {
	sent := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent++ }))
	defer backend.Close()
	server := NewServer(mustCA(t), NewAudit(io.Discard))
	server.Transport = rewriteTo(backend.URL)
	server.signIns = openSignIns(t, t.TempDir(), &provider{answer: func(url.Values) (int, string) { return 500, "" }})
	oauth := OAuth{TokenURL: "https://idp.example/oauth/token", RevokeURL: "https://idp.example/oauth/revoke"}
	for _, serve := range []func(http.ResponseWriter, *http.Request, string, OAuth) (int, *Reason){server.serveToken, server.serveRevoke} {
		// The proxy cannot see a stand-in in a body it cannot read, so it does not pass the body on either.
		r := httptest.NewRequest("POST", oauth.TokenURL, strings.NewReader("\x1f\x8b compressed "+standIn("rt")))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Content-Encoding", "gzip")
		w := httptest.NewRecorder()
		if status, _ := serve(w, r, "idp", oauth); status != http.StatusUnsupportedMediaType || w.Code != status || w.Header().Get("Accept-Encoding") != "identity" {
			t.Errorf("status %d %d, Accept-Encoding %q: %s", status, w.Code, w.Header().Get("Accept-Encoding"), w.Body.String())
		}
	}
	if sent != 0 {
		t.Errorf("%d compressed request(s) went to the provider", sent)
	}
}

// rewriteTo sends every request to base, whatever its URL says.
func rewriteTo(base string) http.RoundTripper {
	target, _ := url.Parse(base)
	return roundTripper(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mustReadDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// One sign-in per service: while it is live, an agent can only refresh with its stand-ins. Another code exchange, a raw
// refresh token or a revoke from an agent never replaces or ends it; the operator's logout does, and then a new sign-in is
// captured.
func TestWhileASignInIsLiveAnAgentCanNeitherReplaceItNorSignTheProjectOut(t *testing.T) {
	var exchanges, revokes []string
	n := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/revoke") {
			revokes = append(revokes, string(data))
			return
		}
		exchanges = append(exchanges, string(data))
		n++
		fmt.Fprintf(w, `{"access_token":"at-real-%d","refresh_token":"rt-real-%d","expires_in":3600}`, n, n)
	}))
	defer backend.Close()
	server := NewServer(mustCA(t), NewAudit(io.Discard))
	server.Transport = rewriteTo(backend.URL)
	server.signIns = openSignIns(t, t.TempDir(), &provider{answer: func(url.Values) (int, string) { return 500, "" }})
	oauth := OAuth{TokenURL: "https://idp.example/oauth/token", RevokeURL: "https://idp.example/oauth/revoke"}
	post := func(serve func(http.ResponseWriter, *http.Request, string, OAuth) (int, *Reason), body string) (int, map[string]any, *Reason) {
		r := httptest.NewRequest("POST", oauth.TokenURL, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		status, reason := serve(w, r, "idp", oauth)
		var answer map[string]any
		json.Unmarshal(w.Body.Bytes(), &answer)
		return status, answer, reason
	}

	_, first, reason := post(server.serveToken, "grant_type=authorization_code&code=c1")
	if len(exchanges) != 1 || !isStandIn(fmt.Sprint(first["access_token"])) || reason != nil {
		t.Fatalf("the first sign-in: %v, %v", first, reason)
	}
	for _, body := range []string{"grant_type=authorization_code&code=c2", "grant_type=refresh_token&refresh_token=rt-stolen",
		"grant_type=urn:ietf:params:oauth:grant-type:device_code&device_code=d"} {
		status, answer, reason := post(server.serveToken, body)
		if status != http.StatusBadRequest || answer["error"] != "invalid_grant" || !strings.Contains(fmt.Sprint(answer["error_description"]), "egzo proxy logout idp") {
			t.Errorf("%s while signed in: %d %v", body, status, answer)
		}
		if reason == nil || reason.Code != CodeSignIn {
			t.Errorf("%s while signed in is not audited as refused: %v", body, reason)
		}
	}
	if len(exchanges) != 1 {
		t.Fatalf("an exchange went to the provider while the project was signed in: %v", exchanges)
	}
	if real, err := server.signIns.access(context.Background(), "idp", oauth, fmt.Sprint(first["access_token"])); err != nil || real != "at-real-1" {
		t.Fatalf("the first sign-in was replaced: %q, %v", real, err)
	}
	if status, refreshed, _ := post(server.serveToken, "grant_type=refresh_token&refresh_token="+fmt.Sprint(first["refresh_token"])); status != 200 || refreshed["access_token"] != first["access_token"] {
		t.Errorf("a refresh with the stand-in: %d %v", status, refreshed)
	}

	// An agent's revoke with a stand-in ends nothing: the client forgets its tokens, the project stays signed in.
	status, _, reason := post(server.serveRevoke, "token="+fmt.Sprint(first["refresh_token"]))
	if status != http.StatusOK || reason == nil || len(revokes) != 0 || server.signIns.status("idp").State != "live" {
		t.Fatalf("an agent's revoke: %d %v, revokes %v, %v", status, reason, revokes, server.signIns.status("idp"))
	}

	// The operator's logout ends it, revoking the real token; the next sign-in is captured.
	if !server.signIns.logout(context.Background(), "idp", oauth, server.transport().RoundTrip) {
		t.Fatal("logout")
	}
	if len(revokes) != 1 || !strings.Contains(revokes[0], "rt-real-1") || server.signIns.status("idp").State != "ended" {
		t.Fatalf("logout: %v, %v", revokes, server.signIns.status("idp"))
	}
	if _, again, reason := post(server.serveToken, "grant_type=authorization_code&code=c3"); len(exchanges) != 2 || !isStandIn(fmt.Sprint(again["access_token"])) || reason != nil {
		t.Errorf("a sign-in after the logout: %v, %v", again, reason)
	}
}

// Two exchanges that both started while there was no sign-in: the first is kept, the second cannot replace it.
func TestACaptureNeverReplacesALiveSignIn(t *testing.T) {
	s := openSignIns(t, t.TempDir(), &provider{answer: func(url.Values) (int, string) { return 500, "" }})
	first, err := s.capture("idp", "", false, tokens{Access: "at-1", Refresh: "rt-1", ExpiresIn: 3600})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture("idp", "", false, tokens{Access: "at-2", Refresh: "rt-2", ExpiresIn: 3600}); !errors.Is(err, errSignedIn) {
		t.Fatalf("a second capture: %v", err)
	}
	if real, _ := s.access(context.Background(), "idp", OAuth{}, first.Access); real != "at-1" {
		t.Errorf("the live sign-in was replaced: %q", real)
	}
}

// A provider that nests tokens in its answer: no field whose name ends in "token", at any depth, reaches the client.
func TestNoTokenNestedInTheProvidersAnswerReachesTheClient(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"access_token":"at-real","refresh_token":"rt-real","expires_in":3600,"token_type":"Bearer","scope":"s",`+
			`"session_token":"st-real","Token":"t-real","account":{"uuid":"a-1","access_token":"at-nested","inner":{"ID_TOKEN":"id-nested"}},`+
			`"grants":[{"refresh_token":"rt-listed","name":"g"}]}`)
	}))
	defer backend.Close()
	server := NewServer(mustCA(t), NewAudit(io.Discard))
	server.Transport = rewriteTo(backend.URL)
	server.signIns = openSignIns(t, t.TempDir(), &provider{answer: func(url.Values) (int, string) { return 500, "" }})
	r := httptest.NewRequest("POST", "https://idp.example/oauth/token", strings.NewReader("grant_type=authorization_code&code=c"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	server.serveToken(w, r, "idp", OAuth{TokenURL: "https://idp.example/oauth/token"})
	answer := w.Body.String()
	for _, real := range []string{"at-real", "rt-real", "st-real", "t-real", "at-nested", "id-nested", "rt-listed"} {
		if strings.Contains(answer, real) {
			t.Errorf("%s reached the client: %s", real, answer)
		}
	}
	for _, kept := range []string{`"token_type":"Bearer"`, `"scope":"s"`, `"uuid":"a-1"`, `"name":"g"`} {
		if !strings.Contains(answer, kept) {
			t.Errorf("%s was dropped: %s", kept, answer)
		}
	}
}
