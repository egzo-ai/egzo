// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package oidctest

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestOnlyARegisteredRedirectURIIsSentBackTo(t *testing.T) {
	provider := New("", "hub", "secret", "http://hub.example/auth/callback")
	server := httptest.NewServer(provider.Handler())
	defer server.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, redirect := range []string{"https://evil.example/auth/callback", "http://hub.example/auth/callback/../x", "http://hub.example/auth/callback?x=1", ""} {
		form, err := client.Get(server.URL + "/authorize?client_id=hub&redirect_uri=" + url.QueryEscape(redirect))
		if err != nil {
			t.Fatal(err)
		}
		form.Body.Close()
		answer, err := client.PostForm(server.URL+"/authorize", url.Values{"user": {"alice"}, "client_id": {"hub"}, "redirect_uri": {redirect}})
		if err != nil {
			t.Fatal(err)
		}
		answer.Body.Close()
		if form.StatusCode != http.StatusBadRequest || answer.StatusCode != http.StatusBadRequest {
			t.Errorf("redirect_uri %q: login page %d, sign-in %d (to %q); want both refused", redirect, form.StatusCode, answer.StatusCode, answer.Header.Get("Location"))
		}
	}
	answer, err := client.PostForm(server.URL+"/authorize", url.Values{"user": {"alice"}, "client_id": {"hub"}, "redirect_uri": {"http://hub.example/auth/callback"}, "state": {"s"}})
	if err != nil {
		t.Fatal(err)
	}
	answer.Body.Close()
	if location := answer.Header.Get("Location"); answer.StatusCode != http.StatusFound || !strings.HasPrefix(location, "http://hub.example/auth/callback?") {
		t.Errorf("registered redirect_uri: %d to %q", answer.StatusCode, location)
	}
}
