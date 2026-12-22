// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"syscall"
	"time"

	"github.com/egzo-ai/egzo/internal/names"
)

// Upstream is what the proxy trusts and may dial on the way out, besides the public internet and the system roots
// (proxy.upstream in egzo.yaml). It travels with the policy.
type Upstream struct {
	// CA is PEM certificates added to the system roots for the TLS the proxy makes to an intercepted host.
	CA string `json:"ca,omitempty"`
	// PrivateHosts are the exact host names the proxy may reach at a private address.
	PrivateHosts []string `json:"private_hosts,omitempty"`
}

// upstream is how the proxy reaches the outside under one Upstream: the transport for the hosts it intercepts and the
// dial for the ones it tunnels.
type upstream struct {
	config    Upstream
	transport *http.Transport
	dial      func(ctx context.Context, network, address string) (net.Conn, error)
	roots     *x509.CertPool
	proxyURL  *url.URL
	lookup    func(ctx context.Context, host string) ([]net.IPAddr, error)
}

func newUpstream(config Upstream) (*upstream, error) {
	var roots *x509.CertPool
	if config.CA != "" {
		system, err := x509.SystemCertPool()
		if err != nil {
			system = x509.NewCertPool()
		}
		if !system.AppendCertsFromPEM([]byte(config.CA)) {
			return nil, errors.New("the upstream CA holds no certificate")
		}
		roots = system
	}
	public := &net.Dialer{Timeout: dialTimeout, Control: publicOnly}
	private := &net.Dialer{Timeout: dialTimeout, Control: notLocal}
	direct := func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err == nil && slices.Contains(config.PrivateHosts, names.NormalizeHost(host)) {
			return private.DialContext(ctx, network, address)
		}
		return public.DialContext(ctx, network, address)
	}
	proxyURL, err := upstreamProxyURL()
	if err != nil {
		return nil, err
	}
	u := &upstream{config: config, roots: roots, proxyURL: proxyURL, lookup: net.DefaultResolver.LookupIPAddr}
	dial := direct
	if proxyURL != nil {
		dial = u.dialViaProxy
	}
	u.dial = dial
	u.transport = &http.Transport{
		ForceAttemptHTTP2:     true,
		DialContext:           dial,
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   defaultHandshakeTimeout,
		ResponseHeaderTimeout: 5 * time.Minute,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
	}
	return u, nil
}

// upstreamProxyURL is the HTTP proxy the proxy sidecar reaches the outside through, when EGZO_UPSTREAM_PROXY names one.
// Projects run inside another network (a company proxy, or an egzo agent whose Docker daemon has its own proxy) need it.
func upstreamProxyURL() (*url.URL, error) {
	value := os.Getenv("EGZO_UPSTREAM_PROXY")
	if value == "" {
		return nil, nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Path != "" && parsed.Path != "/" {
		return nil, fmt.Errorf("EGZO_UPSTREAM_PROXY %q is not an http proxy URL", value)
	}
	return parsed, nil
}

func proxyHostPort(proxyURL *url.URL) string {
	if proxyURL.Port() != "" {
		return net.JoinHostPort(proxyURL.Hostname(), proxyURL.Port())
	}
	port := "80"
	if proxyURL.Scheme == "https" {
		port = "443"
	}
	return net.JoinHostPort(proxyURL.Hostname(), port)
}

// dialViaProxy checks where address leads before opening the tunnel through the upstream proxy: a name must resolve
// locally to addresses the proxy may dial (all public, or non-local for a PrivateHosts name). The tunnel names the
// original host, so an upstream egzo proxy can match its egress profile and SNI. A local DNS that is unavailable
// (egzo-in-egzo sandboxes have no DNS) leaves the name to the upstream proxy, which is then trusted to resolve and
// apply its own destination policy (an outer egzo proxy does).
func (u *upstream) dialViaProxy(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if _, err := u.resolveAllowed(ctx, host, port); err != nil && !unresolved(err) {
		return nil, err
	}
	return dialThroughProxy(ctx, u.proxyURL, address, u.roots)
}

// resolveAllowed resolves host and checks every address the proxy may dial for it: a private host may reach a
// private address but never a loopback, link-local or other local one; every other host must resolve to public addresses.
func (u *upstream) resolveAllowed(ctx context.Context, host, port string) ([]net.IP, error) {
	host = names.NormalizeHost(host)
	privateHost := slices.Contains(u.config.PrivateHosts, host)
	check := func(ip net.IP) error {
		if privateHost {
			return notLocal("tcp", net.JoinHostPort(ip.String(), port), nil)
		}
		if !isPublic(ip) {
			return fmt.Errorf("%s is not a public address", ip)
		}
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if err := check(ip); err != nil {
			return nil, err
		}
		return []net.IP{ip}, nil
	}
	lookup := u.lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	addrs, err := lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, &net.DNSError{Name: host, Err: "no addresses", IsNotFound: true}
	}
	out := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if err := check(addr.IP); err != nil {
			return nil, fmt.Errorf("%s: %w", host, err)
		}
		out = append(out, addr.IP)
	}
	return out, nil
}

// unresolved reports whether err is the local resolver being unavailable or not knowing a name, the one case where the
// name is left to the upstream proxy.
func unresolved(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr)
}

// dialThroughProxy opens a tunnel to address through an HTTP proxy with CONNECT, sending its Basic credentials when it has
// them. An https upstream proxy is reached over TLS, verified against roots.
func dialThroughProxy(ctx context.Context, proxyURL *url.URL, address string, roots *x509.CertPool) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", proxyHostPort(proxyURL))
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(dialTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if proxyURL.Scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: proxyURL.Hostname(), RootCAs: roots, MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("upstream proxy TLS: %w", err)
		}
		conn = tlsConn
	}
	request := "CONNECT " + address + " HTTP/1.1\r\nHost: " + address + "\r\n"
	if proxyURL.User != nil {
		password, _ := proxyURL.User.Password()
		auth := base64.StdEncoding.EncodeToString([]byte(proxyURL.User.Username() + ":" + password))
		request += "Proxy-Authorization: Basic " + auth + "\r\n"
	}
	request += "\r\n"
	if _, err := io.WriteString(conn, request); err != nil {
		_ = conn.Close()
		return nil, err
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("upstream proxy refused CONNECT %s: %s", address, response.Status)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if reader.Buffered() > 0 {
		return &bufferedConn{Conn: conn, reader: reader}, nil
	}
	return conn, nil
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// notLocal is the dial check for a private host: a private address is what it is for, but never loopback, a link-local
// address such as a cloud metadata endpoint, or an unspecified or multicast one.
func notLocal(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if v4 := embeddedIPv4(ip); v4 != nil {
		ip = v4 // what a gateway on the way may turn it into
	}
	if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return fmt.Errorf("%s is a local address", host)
	}
	return nil
}

// setUpstream switches to the upstream of a policy, when it differs from the one in use.
func (s *Server) setUpstream(config Upstream) error {
	current := s.upstream.Load()
	if current != nil && current.config.CA == config.CA && slices.Equal(current.config.PrivateHosts, config.PrivateHosts) {
		return nil
	}
	next, err := newUpstream(config)
	if err != nil {
		return err
	}
	s.upstream.Store(next)
	if current != nil {
		current.transport.CloseIdleConnections()
	}
	return nil
}

// transport reaches the upstream of an intercepted host.
func (s *Server) transport() http.RoundTripper {
	if s.Transport != nil {
		return s.Transport
	}
	return s.upstream.Load().transport
}

// dial reaches the upstream of a tunnelled host.
func (s *Server) dial(ctx context.Context, network, address string) (net.Conn, error) {
	if s.Dial != nil {
		return s.Dial(ctx, network, address)
	}
	return s.upstream.Load().dial(ctx, network, address)
}
