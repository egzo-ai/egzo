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
		if err == nil && slices.Contains(config.PrivateHosts, host) {
			return private.DialContext(ctx, network, address)
		}
		return public.DialContext(ctx, network, address)
	}
	proxyURL, err := upstreamProxyURL()
	if err != nil {
		return nil, err
	}
	transportDial := direct
	dial := direct
	if proxyURL != nil {
		plain := &net.Dialer{Timeout: dialTimeout}
		proxyAddr := proxyHostPort(proxyURL)
		transportDial = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address == proxyAddr {
				return plain.DialContext(ctx, network, address)
			}
			return direct(ctx, network, address)
		}
		dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			return dialThroughProxy(ctx, proxyURL, address)
		}
	}
	transport := &http.Transport{
		ForceAttemptHTTP2:     true,
		DialContext:           transportDial,
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   defaultHandshakeTimeout,
		ResponseHeaderTimeout: 5 * time.Minute,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
	}
	if proxyURL != nil {
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	return &upstream{config: config, transport: transport, dial: dial}, nil
}

// upstreamProxyURL is the HTTP proxy the proxy sidecar reaches the outside through, when EGZO_UPSTREAM_PROXY names one.
// Projects run inside another network (a company proxy, or an egzo agent whose Docker daemon has its own proxy) need it.
func upstreamProxyURL() (*url.URL, error) {
	value := os.Getenv("EGZO_UPSTREAM_PROXY")
	if value == "" {
		return nil, nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("EGZO_UPSTREAM_PROXY %q is not an http proxy URL", value)
	}
	return parsed, nil
}

func proxyHostPort(proxyURL *url.URL) string {
	if proxyURL.Port() != "" {
		return net.JoinHostPort(proxyURL.Hostname(), proxyURL.Port())
	}
	return net.JoinHostPort(proxyURL.Hostname(), "80")
}

// dialThroughProxy opens a tunnel to address through an HTTP proxy with CONNECT, sending its Basic credentials when it has them.
func dialThroughProxy(ctx context.Context, proxyURL *url.URL, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", proxyHostPort(proxyURL))
	if err != nil {
		return nil, err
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
	if reader.Buffered() > 0 {
		return &bufferedConn{Conn: conn, reader: reader}, nil
	}
	return conn, nil
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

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
