// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAPrivateHostMayBeDialedAtAPrivateAddressButNeverALocalOne(t *testing.T) {
	up, err := newUpstream(Upstream{PrivateHosts: []string{"idp.internal.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := notLocal("tcp", "10.1.2.3:443", nil); err != nil {
		t.Errorf("a private address of a private host: %v", err)
	}
	for _, address := range []string{"127.0.0.1:443", "169.254.169.254:443", "[::1]:443", "0.0.0.0:443",
		"[64:ff9b::a9fe:a9fe]:443", "[2002:7f00:1::1]:443", "[::7f00:1]:443", "[::ffff:0:7f00:1]:443", "[::ffff:0:a9fe:a9fe]:443"} {
		if notLocal("tcp", address, nil) == nil {
			t.Errorf("%s was allowed", address)
		}
	}
	listener, _ := net.Listen("tcp", "127.0.0.1:0")
	defer listener.Close()
	if conn, err := up.dial(context.Background(), "tcp", listener.Addr().String()); err == nil {
		conn.Close()
		t.Error("an address that is no private host was dialed at a loopback address")
	}
}

func TestTheUpstreamCAIsTrustedForInterceptedHosts(t *testing.T) {
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "internal") }))
	defer backend.Close()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: backend.Certificate().Raw}))
	server := NewServer(mustCA(t), NewAudit(io.Discard))
	get := func() error {
		request, _ := http.NewRequest("GET", backend.URL, nil)
		response, err := server.transport().RoundTrip(request)
		if err == nil {
			response.Body.Close()
		}
		return err
	}
	server.upstream.Load().transport.DialContext = (&net.Dialer{}).DialContext // the backend listens on loopback
	if err := get(); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("an unknown CA was trusted: %v", err)
	}
	if err := server.SetPolicy(&Policy{Hash: "h", Upstream: &Upstream{CA: ca}}); err != nil {
		t.Fatal(err)
	}
	server.upstream.Load().transport.DialContext = (&net.Dialer{}).DialContext
	if err := get(); err != nil {
		t.Errorf("the upstream CA is not trusted: %v", err)
	}
	if server.SetPolicy(&Policy{Hash: "h2", Upstream: &Upstream{CA: "not pem"}}) == nil {
		t.Error("an upstream CA without a certificate was accepted")
	}
}

type recordedProxyRequest struct {
	line, headers string
}

// startTestProxy is a minimal CONNECT proxy that answers every tunnel with 200, recording the request.
func startTestProxy(t *testing.T, tlsConfig *tls.Config) (addr string, requests <-chan recordedProxyRequest, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if tlsConfig != nil {
		ln = tls.NewListener(ln, tlsConfig)
	}
	ch := make(chan recordedProxyRequest, 16)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				reader := bufio.NewReader(c)
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				var headers strings.Builder
				for {
					l, err := reader.ReadString('\n')
					if err != nil || l == "\r\n" || l == "\n" {
						break
					}
					headers.WriteString(l)
				}
				ch <- recordedProxyRequest{strings.TrimSpace(line), headers.String()}
				_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
				_, _ = io.Copy(io.Discard, reader)
			}(conn)
		}
	}()
	return ln.Addr().String(), ch, func() { _ = ln.Close() }
}

// startTunnelingProxy answers CONNECT with 200 and then relays the connection to target.
func startTunnelingProxy(t *testing.T, target string) (addr string, requests <-chan recordedProxyRequest, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan recordedProxyRequest, 16)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				reader := bufio.NewReader(c)
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				var headers strings.Builder
				for {
					l, err := reader.ReadString('\n')
					if err != nil || l == "\r\n" || l == "\n" {
						break
					}
					headers.WriteString(l)
				}
				ch <- recordedProxyRequest{strings.TrimSpace(line), headers.String()}
				backend, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer backend.Close()
				_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
				go func() { _, _ = io.Copy(backend, reader) }()
				_, _ = io.Copy(c, backend)
			}(conn)
		}
	}()
	return ln.Addr().String(), ch, func() { _ = ln.Close() }
}

func TestTheInterceptedTransportUsesTheUpstreamProxy(t *testing.T) {
	ca, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := NewMinter(ca).Certificate("example.test")
	if err != nil {
		t.Fatal(err)
	}
	backend, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{*leaf}})
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go http.Serve(backend, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "through the upstream")
	}))
	addr, requests, stop := startTunnelingProxy(t, backend.Addr().String())
	defer stop()
	t.Setenv("EGZO_UPSTREAM_PROXY", "http://"+addr)
	up, err := newUpstream(Upstream{CA: string(ca.CertPEM)})
	if err != nil {
		t.Fatal(err)
	}
	up.lookup = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	request, _ := http.NewRequest("GET", "https://example.test/", nil)
	response, err := up.transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if string(body) != "through the upstream" {
		t.Errorf("body = %q", body)
	}
	if recorded := <-requests; recorded.line != "CONNECT 93.184.216.34:443 HTTP/1.1" {
		t.Errorf("CONNECT = %q", recorded.line)
	}
}

func TestAnUpstreamProxyIsReachedAfterTheNameResolvesPublicWithCredentials(t *testing.T) {
	addr, requests, stop := startTestProxy(t, nil)
	defer stop()
	t.Setenv("EGZO_UPSTREAM_PROXY", "http://user:pass@"+addr)
	up, err := newUpstream(Upstream{})
	if err != nil {
		t.Fatal(err)
	}
	up.lookup = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn, err := up.dial(ctx, "tcp", "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	request := <-requests
	if request.line != "CONNECT 93.184.216.34:443 HTTP/1.1" {
		t.Errorf("CONNECT = %q", request.line)
	}
	if !strings.Contains(request.headers, "Proxy-Authorization: Basic dXNlcjpwYXNz\r\n") {
		t.Errorf("headers = %q", request.headers)
	}
}

func TestAnUpstreamProxyIsNotAskedToResolveAPrivateAddress(t *testing.T) {
	addr, requests, stop := startTestProxy(t, nil)
	defer stop()
	t.Setenv("EGZO_UPSTREAM_PROXY", "http://"+addr)
	for _, ip := range []string{"10.1.2.3", "169.254.169.254", "127.0.0.1"} {
		up, err := newUpstream(Upstream{})
		if err != nil {
			t.Fatal(err)
		}
		up.lookup = func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
		}
		if conn, err := up.dial(context.Background(), "tcp", "example.com:443"); err == nil {
			conn.Close()
			t.Errorf("%s was reached", ip)
		}
	}
	select {
	case request := <-requests:
		t.Fatalf("the upstream proxy was asked: %s", request.line)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAPrivateHostMayUseAPrivateAddressThroughTheUpstreamProxyButNotALocalOne(t *testing.T) {
	addr, requests, stop := startTestProxy(t, nil)
	defer stop()
	t.Setenv("EGZO_UPSTREAM_PROXY", "http://"+addr)
	for _, tc := range []struct {
		host, ip, line string
		ok             bool
	}{
		{"idp.internal.example", "10.1.2.3", "CONNECT 10.1.2.3:443 HTTP/1.1", true},
		{"idp.internal.example.", "10.1.2.4", "CONNECT 10.1.2.4:443 HTTP/1.1", true},
		{"idp.internal.example", "169.254.169.254", "", false},
		{"idp.internal.example", "127.0.0.1", "", false},
	} {
		up, err := newUpstream(Upstream{PrivateHosts: []string{"idp.internal.example"}})
		if err != nil {
			t.Fatal(err)
		}
		up.lookup = func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP(tc.ip)}}, nil
		}
		conn, err := up.dial(context.Background(), "tcp", tc.host+":443")
		if tc.ok {
			if err != nil {
				t.Errorf("%s: %v", tc.ip, err)
				continue
			}
			conn.Close()
			if request := <-requests; request.line != tc.line {
				t.Errorf("%s: CONNECT = %q, want %q", tc.ip, request.line, tc.line)
			}
		} else if err == nil {
			conn.Close()
			t.Errorf("%s was allowed", tc.ip)
		}
	}
}

func TestADNSErrorFailsClosedByDefault(t *testing.T) {
	addr, requests, stop := startTestProxy(t, nil)
	defer stop()
	t.Setenv("EGZO_UPSTREAM_PROXY", "http://"+addr)
	lookups := []func(context.Context, string) ([]net.IPAddr, error){
		func(context.Context, string) ([]net.IPAddr, error) {
			return nil, &net.DNSError{Name: "example.com", Err: "no such host", IsNotFound: true}
		},
		func(context.Context, string) ([]net.IPAddr, error) {
			return nil, &net.DNSError{Name: "example.com", Err: "i/o timeout", IsTimeout: true}
		},
		func(context.Context, string) ([]net.IPAddr, error) {
			return nil, &net.DNSError{Name: "example.com", Err: "server misbehaving", IsTemporary: true}
		},
		func(context.Context, string) ([]net.IPAddr, error) { return nil, nil },
	}
	for _, lookup := range lookups {
		up, err := newUpstream(Upstream{})
		if err != nil {
			t.Fatal(err)
		}
		up.lookup = lookup
		if conn, err := up.dial(context.Background(), "tcp", "example.com:443"); err == nil {
			conn.Close()
			t.Error("a name that did not resolve was forwarded to the upstream proxy")
		}
	}
	select {
	case request := <-requests:
		t.Fatalf("the upstream proxy was asked: %s", request.line)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAnUpstreamProxyResolvesNamesOnlyWhenOptedIn(t *testing.T) {
	addr, requests, stop := startTestProxy(t, nil)
	defer stop()
	t.Setenv("EGZO_UPSTREAM_PROXY", "http://"+addr)
	t.Setenv("EGZO_UPSTREAM_RESOLVES", "1")
	up, err := newUpstream(Upstream{})
	if err != nil {
		t.Fatal(err)
	}
	up.lookup = func(context.Context, string) ([]net.IPAddr, error) {
		return nil, &net.DNSError{Name: "example.com", Err: "server misbehaving", IsTemporary: true}
	}
	conn, err := up.dial(context.Background(), "tcp", "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if request := <-requests; request.line != "CONNECT example.com:443 HTTP/1.1" {
		t.Errorf("CONNECT = %q", request.line)
	}
}

func TestTheOptInStillRefusesLocallyPrivateAnswers(t *testing.T) {
	addr, requests, stop := startTestProxy(t, nil)
	defer stop()
	t.Setenv("EGZO_UPSTREAM_PROXY", "http://"+addr)
	t.Setenv("EGZO_UPSTREAM_RESOLVES", "1")
	up, err := newUpstream(Upstream{})
	if err != nil {
		t.Fatal(err)
	}
	up.lookup = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.5")}}, nil
	}
	if conn, err := up.dial(context.Background(), "tcp", "rebind.example:443"); err == nil {
		conn.Close()
		t.Error("a locally private answer was forwarded with the opt-in")
	}
	select {
	case request := <-requests:
		t.Fatalf("the upstream proxy was asked: %s", request.line)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestNonCanonicalNumericAndZonedHostsAreRefused(t *testing.T) {
	addr, requests, stop := startTestProxy(t, nil)
	defer stop()
	t.Setenv("EGZO_UPSTREAM_PROXY", "http://"+addr)
	t.Setenv("EGZO_UPSTREAM_RESOLVES", "1")
	for _, host := range []string{"2130706433", "0x7f.1", "2852039166", "127.1", "0177.0.0.1", "fe80::1%25eth0"} {
		up, err := newUpstream(Upstream{})
		if err != nil {
			t.Fatal(err)
		}
		up.lookup = func(context.Context, string) ([]net.IPAddr, error) {
			t.Errorf("%s: lookup was called", host)
			return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
		}
		if conn, err := up.dial(context.Background(), "tcp", net.JoinHostPort(host, "443")); err == nil {
			conn.Close()
			t.Errorf("%s was accepted", host)
		}
	}
	select {
	case request := <-requests:
		t.Fatalf("the upstream proxy was asked: %s", request.line)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAnHTTPSUpstreamProxyIsDialedWithTLSAndItsDefaultPortIs443(t *testing.T) {
	ca, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := NewMinter(ca).Certificate("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	addr, requests, stop := startTestProxy(t, &tls.Config{Certificates: []tls.Certificate{*leaf}})
	defer stop()
	t.Setenv("EGZO_UPSTREAM_PROXY", "https://user:pass@"+addr)
	up, err := newUpstream(Upstream{CA: string(ca.CertPEM)})
	if err != nil {
		t.Fatal(err)
	}
	up.lookup = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	conn, err := up.dial(context.Background(), "tcp", "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if request := <-requests; request.line != "CONNECT 93.184.216.34:443 HTTP/1.1" {
		t.Errorf("CONNECT = %q", request.line)
	}
	parsed, _ := url.Parse("https://proxy.example")
	if proxyHostPort(parsed) != "proxy.example:443" {
		t.Errorf("https default port = %q", proxyHostPort(parsed))
	}
}

func TestAnUpstreamProxyConnectStalledByThePeerHonorsTheContextDeadline(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = bufio.NewReader(conn).ReadString('\n') // accept the CONNECT, never answer
		<-time.After(2 * time.Second)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if conn, err := dialThroughProxy(ctx, &url.URL{Scheme: "http", Host: ln.Addr().String()}, "example.com:443", nil); err == nil {
		conn.Close()
		t.Fatal("a stalled CONNECT answered")
	}
	if time.Since(started) > time.Second {
		t.Errorf("the stalled CONNECT waited %v", time.Since(started))
	}
}

func TestAnInvalidUpstreamProxyIsRefusedWithoutLeakingItsPassword(t *testing.T) {
	for _, value := range []string{"not a url", "ftp://user:supersecret@proxy.example", "http://user:supersecret@proxy.example/path"} {
		t.Setenv("EGZO_UPSTREAM_PROXY", value)
		_, err := newUpstream(Upstream{})
		if err == nil {
			t.Errorf("%q was accepted", value)
			continue
		}
		if strings.Contains(err.Error(), "supersecret") {
			t.Errorf("the error leaks the password: %v", err)
		}
	}
	t.Setenv("EGZO_UPSTREAM_PROXY", "")
	t.Setenv("EGZO_UPSTREAM_RESOLVES", "yes")
	if _, err := newUpstream(Upstream{}); err == nil {
		t.Error("an invalid EGZO_UPSTREAM_RESOLVES was accepted")
	}
}
