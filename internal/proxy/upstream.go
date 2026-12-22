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
	"strings"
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
	config           Upstream
	transport        *http.Transport
	dial             func(ctx context.Context, network, address string) (net.Conn, error)
	roots            *x509.CertPool
	proxyURL         *url.URL
	upstreamResolves bool
	lookup           func(ctx context.Context, host string) ([]net.IPAddr, error)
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
	upstreamResolves, err := upstreamResolvesName()
	if err != nil {
		return nil, err
	}
	u := &upstream{config: config, roots: roots, proxyURL: proxyURL, upstreamResolves: upstreamResolves, lookup: net.DefaultResolver.LookupIPAddr}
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
		(parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Path != "" && parsed.Path != "/" ||
		parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("EGZO_UPSTREAM_PROXY is not an http or https proxy URL")
	}
	return parsed, nil
}

// upstreamResolvesName reports whether the upstream proxy resolves destination names itself (EGZO_UPSTREAM_RESOLVES=1).
// It is an explicit opt-in for egzo in egzo, where local DNS is unavailable and the upstream is an egzo proxy that applies
// the destination policy itself.
func upstreamResolvesName() (bool, error) {
	switch os.Getenv("EGZO_UPSTREAM_RESOLVES") {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, errors.New("EGZO_UPSTREAM_RESOLVES must be 1 or unset")
	}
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

// dialViaProxy opens a tunnel to address through the upstream proxy. By default it resolves and checks destination
// addresses locally and connects to a checked address, so neither a DNS error nor DNS rebinding can make the upstream
// reach a private or metadata address. EGZO_UPSTREAM_RESOLVES=1 explicitly leaves resolution to the upstream proxy for
// egzo in egzo, where local DNS is unavailable and the outer egzo proxy applies the destination policy itself.
func (u *upstream) dialViaProxy(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if nonCanonicalNumericHost(host) || strings.Contains(host, "%") {
		return nil, fmt.Errorf("%s is not a canonical host name or address", host)
	}
	ips, err := u.resolveAllowed(ctx, host, port)
	if err != nil {
		if u.upstreamResolves && unresolved(err) {
			return dialThroughProxy(ctx, u.proxyURL, address, u.roots)
		}
		return nil, err
	}
	var last error
	for _, ip := range ips {
		conn, err := dialThroughProxy(ctx, u.proxyURL, net.JoinHostPort(ip.String(), port), u.roots)
		if err == nil {
			return conn, nil
		}
		last = err
	}
	if last == nil {
		last = fmt.Errorf("%s has no address to reach", host)
	}
	return nil, last
}

// nonCanonicalNumericHost reports a host that is not a canonical IP address but that inet_aton-style resolvers (some
// upstream proxies among them) read as one: 2130706433, 0x7f.1, 127.1, 0177.0.0.1. A canonical IP is left to the
// address check.
func nonCanonicalNumericHost(host string) bool {
	host = names.NormalizeHost(host)
	if host == "" || net.ParseIP(host) != nil || strings.Contains(host, ":") || strings.Contains(host, "%") {
		return false
	}
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		hex := strings.HasPrefix(part, "0x") || strings.HasPrefix(part, "0X")
		if hex {
			part = part[2:]
		}
		if part == "" {
			return false
		}
		digits := true
		for _, c := range part {
			if !(c >= '0' && c <= '9') && !(hex && (c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F')) {
				digits = false
				break
			}
		}
		if !digits {
			return false
		}
	}
	return true
}

// resolveAllowed resolves host and checks every address the proxy may dial for it: a private host may reach a
// private address but never a loopback, link-local or other local one; every other host must resolve to public addresses.
func (u *upstream) resolveAllowed(ctx context.Context, host, port string) ([]net.IP, error) {
	host = names.NormalizeHost(host)
	if nonCanonicalNumericHost(host) || strings.Contains(host, "%") {
		return nil, fmt.Errorf("%s is not a canonical host name or address", host)
	}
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

// unresolved reports whether err is the local resolver having no answer for a name, the only case where
// EGZO_UPSTREAM_RESOLVES=1 leaves the name to an outer egzo proxy.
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

func (c *bufferedConn) CloseWrite() error {
	if closer, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return closer.CloseWrite()
	}
	return nil
}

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
