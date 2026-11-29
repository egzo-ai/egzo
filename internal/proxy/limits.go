// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"fmt"
	"io"
	"net"
	"sync"
	"syscall"
	"time"
)

// Defaults for what one agent, or all of them together, may hold open at the proxy, and how long a
// connection may stay silent. The proxy is shared by every agent of the project, so a compromised
// agent must not be able to use up what the others need.
const (
	defaultMaxPerAgent = 256
	defaultMaxTotal    = 2048
	defaultIdleTimeout = 10 * time.Minute
)

// limiter counts open connections per agent and in all.
type limiter struct {
	mu       sync.Mutex
	perAgent map[string]int
	total    int
}

// acquire takes a slot for agent, or says why there is none. release gives it back.
func (l *limiter) acquire(agent string, maxPerAgent, maxTotal int) (release func(), reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.perAgent == nil {
		l.perAgent = map[string]int{}
	}
	switch {
	case l.perAgent[agent] >= maxPerAgent:
		return nil, fmt.Sprintf("too many connections: agent %s already holds %d", agent, maxPerAgent)
	case l.total >= maxTotal:
		return nil, fmt.Sprintf("too many connections: the proxy already holds %d", maxTotal)
	}
	l.perAgent[agent]++
	l.total++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.perAgent[agent]--; l.perAgent[agent] <= 0 {
				delete(l.perAgent, agent)
			}
			l.total--
		})
	}, ""
}

// idleConn gives every read and write its own deadline, so a connection that goes quiet is closed
// while one that keeps moving data is not. A deadline set on the connection from outside, such as the
// handshake timeout or the HTTP server's header timeout, is a hard limit the idle deadline never
// extends: a peer that sends one byte per idle period does not get past it.
type idleConn struct {
	net.Conn
	idle time.Duration
	// mu makes "load the external limit, set the underlying deadline" one step, so a deadline set from
	// outside (net/http aborts a pending read with a deadline in the past) is never overwritten by a
	// Read or Write that loaded the old limit just before. It is never held across a blocking Read or Write.
	mu sync.Mutex
	// the deadlines set from outside, in Unix nanoseconds, 0 for none
	readLimit, writeLimit int64
}

func newIdleConn(conn net.Conn, idle time.Duration) *idleConn {
	return &idleConn{Conn: conn, idle: idle}
}

// deadline is the sooner of now+idle and the limit.
func (c *idleConn) deadline(limit int64) time.Time {
	deadline := time.Now().Add(c.idle)
	if limit != 0 && limit < deadline.UnixNano() {
		return time.Unix(0, limit)
	}
	return deadline
}

func (c *idleConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	_ = c.Conn.SetReadDeadline(c.deadline(c.readLimit)) // fails only once closed, which the next read or write reports
	c.mu.Unlock()
	return c.Conn.Read(p)
}

func (c *idleConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	_ = c.Conn.SetWriteDeadline(c.deadline(c.writeLimit)) // fails only once closed, which the next read or write reports
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func limitOf(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func (c *idleConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readLimit, c.writeLimit = limitOf(t), limitOf(t)
	return c.Conn.SetDeadline(t)
}

func (c *idleConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readLimit = limitOf(t)
	return c.Conn.SetReadDeadline(t)
}

func (c *idleConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeLimit = limitOf(t)
	return c.Conn.SetWriteDeadline(t)
}

// copyIdle copies src to dst with an idle timeout on both sides, and reports how many bytes moved.
func copyIdle(dst, src net.Conn, idle time.Duration) int64 {
	n, _ := io.Copy(newIdleConn(dst, idle), newIdleConn(src, idle))
	return n
}

// publicRanges are the address blocks that are not part of the public internet and not caught by the
// net.IP predicates. The IPv6 prefixes that carry an IPv4 address (NAT64, 6to4, Teredo, IPv4-compatible, IPv4-translated) are refused
// whole: a gateway on the way may turn one into the IPv4 address it holds, a private one included.
var publicRanges = func() []*net.IPNet {
	var blocks []*net.IPNet
	for _, cidr := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"::/96", "::ffff:0:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "2001::/32", "2002::/16", "2001:db8::/32"} {
		_, block, _ := net.ParseCIDR(cidr)
		blocks = append(blocks, block)
	}
	return blocks
}()

// embeddedIPv4 is the IPv4 address an IPv6 address carries for a transition mechanism a gateway on the way may apply:
// NAT64 (64:ff9b::/96, 64:ff9b:1::/48), 6to4 (2002::/16), Teredo (2001::/32, the client's address inverted), an
// IPv4-compatible address (::/96) or an IPv4-translated one (::ffff:0:0:0/96, SIIT). Nil for any other address; an IPv4-mapped
// address (::ffff:0:0/96) is an IPv4 address to net.IP already.
func embeddedIPv4(ip net.IP) net.IP {
	if ip.To4() != nil || len(ip) != net.IPv6len {
		return nil
	}
	switch {
	case ip[0] == 0x00 && ip[1] == 0x64 && ip[2] == 0xff && ip[3] == 0x9b: // 64:ff9b::/96 and 64:ff9b:1::/48
		return net.IPv4(ip[12], ip[13], ip[14], ip[15])
	case ip[0] == 0x20 && ip[1] == 0x02:
		return net.IPv4(ip[2], ip[3], ip[4], ip[5])
	case ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0 && ip[3] == 0:
		return net.IPv4(^ip[12], ^ip[13], ^ip[14], ^ip[15])
	case net.IP(ip[:8]).Equal(make(net.IP, 8)) && ip[8] == 0xff && ip[9] == 0xff && ip[10] == 0 && ip[11] == 0:
		return net.IPv4(ip[12], ip[13], ip[14], ip[15])
	case !ip.IsUnspecified() && !ip.IsLoopback() && net.IP(ip[:12]).Equal(make(net.IP, 12)):
		return net.IPv4(ip[12], ip[13], ip[14], ip[15])
	}
	return nil
}

// isPublic reports whether ip is an address on the public internet. The proxy sits on every agent's
// network, so it must never be a way to reach loopback, a private network, link-local services such as
// a cloud metadata endpoint, or another agent.
func isPublic(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, block := range publicRanges {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}

// publicOnly is a net.Dialer Control function: it runs on the address a name resolved to, just before
// connecting, so it also covers a name whose DNS answer points inside.
func publicOnly(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if !isPublic(net.ParseIP(host)) {
		return fmt.Errorf("%s is not a public address", host)
	}
	return nil
}
