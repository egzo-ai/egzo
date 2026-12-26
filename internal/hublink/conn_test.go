// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestDialProxyGoesDirectToALoopbackHub(t *testing.T) {
	const proxy = "http://user:secret@proxy.example:3128"
	for _, hub := range []string{
		"http://localhost:8080", "https://LOCALHOST:8443", "http://127.0.0.1:8080",
		"https://127.0.0.2:8443", "http://[::1]:8080",
	} {
		got, err := dialProxy(hub, proxy)
		if err != nil || got != nil {
			t.Errorf("%s: proxy = %v, err %v, want direct", hub, got, err)
		}
	}
	got, err := dialProxy("https://hub.example.org", proxy)
	if err != nil || got == nil || got.Host != "proxy.example:3128" {
		t.Errorf("remote hub: proxy = %v, err %v", got, err)
	}
	if _, err := dialProxy("https://hub.example.org", "://bad"); err == nil {
		t.Error("a bad proxy was accepted")
	}
}

func TestDialerDialsALoopbackHubDirectlyWithAProxySet(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		http.Error(w, "the proxy must not be used", http.StatusBadGateway)
	}))
	defer proxy.Close()

	done := make(chan struct{})
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, err := Accept(w, r)
		if err != nil {
			return
		}
		defer func() { _ = session.Close() }()
		<-done
	}))
	defer hub.Close()
	defer close(done)
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: hub.Certificate().Raw})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := Dialer{Hub: hub.URL, CA: cert, Proxy: proxy.URL}.Dial(ctx)
	if err != nil {
		t.Fatalf("direct dial to a loopback hub failed with a proxy set: %v", err)
	}
	_ = session.Close()
	if hits := proxyHits.Load(); hits != 0 {
		t.Errorf("the proxy was used %d time(s)", hits)
	}
}
