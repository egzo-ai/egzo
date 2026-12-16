package hub

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/push"
)

// The Web Push HTTP client: an endpoint is a URL a signed-in user gives the hub, so it must not become a way to make the hub reach
// private or metadata services. Requests are https only, redirects are never followed, and every connection is checked at dial time
// to a public unicast address (which also covers DNS rebinding).

var (
	cgnat          = netip.MustParsePrefix("100.64.0.0/10")
	benchmarking   = netip.MustParsePrefix("198.18.0.0/15")
	reserved240    = netip.MustParsePrefix("240.0.0.0/4")
	nat64WellKnown = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local     = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour      = netip.MustParsePrefix("2002::/16")
)

type pushProxyFunc func(*http.Request) (*url.URL, error)
type lookupIPFunc func(context.Context, string) ([]net.IPAddr, error)

// newPushClient builds the production client, honouring the usual proxy environment variables.
func newPushClient() *http.Client {
	return newPushClientWith(http.ProxyFromEnvironment, nil)
}

// newPushClientWith builds the client with an injectable proxy/lookup for tests. proxy nil means no proxy.
func newPushClientWith(proxy pushProxyFunc, lookup lookupIPFunc) *http.Client {
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	timeouts := func(t *http.Transport) *http.Transport {
		t.TLSHandshakeTimeout = 10 * time.Second
		t.ResponseHeaderTimeout = 10 * time.Second
		t.ForceAttemptHTTP2 = true
		return t
	}
	// Direct sends dial the endpoint themselves, so the dialer's Control hook can refuse non-public IPs (including after DNS).
	direct := timeouts(&http.Transport{DialContext: publicOnlyDialer().DialContext})
	// Behind a proxy the dial target is the proxy, which is usually private or loopback (10.x, 127.0.0.1, a sidecar): the plain
	// dialer lets that connection happen, and the proxy is the operator's egress control over where the request can go.
	proxied := timeouts(&http.Transport{Proxy: proxy, DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext})
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: &pushRoundTripper{direct: direct, proxied: proxied, proxy: proxy, lookup: lookup},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type pushRoundTripper struct {
	direct, proxied *http.Transport
	proxy           pushProxyFunc
	lookup          lookupIPFunc
}

func (t *pushRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || !strings.EqualFold(req.URL.Scheme, "https") {
		return nil, fmt.Errorf("push endpoint must use https")
	}
	if t.proxy != nil {
		proxyURL, err := t.proxy(req)
		if err != nil {
			return nil, err
		}
		if proxyURL != nil {
			// An intermediary dials the push service, so its own egress rules decide what the proxy may reach. Still refuse private IP
			// literals and local names, and a name that resolves locally to a non-public address. If the local lookup fails (no local
			// DNS; the proxy resolves names), allow the request and let the proxy decide: behind a proxy, the proxy bounds pushes.
			if err := checkProxiedHost(req.Context(), t.lookup, req.URL.Hostname()); err != nil {
				return nil, err
			}
			return t.proxied.RoundTrip(req)
		}
	}
	return t.direct.RoundTrip(req)
}

func checkProxiedHost(ctx context.Context, lookup lookupIPFunc, host string) error {
	if err := push.ValidateHost(host); err != nil {
		return err
	}
	if addr, err := netip.ParseAddr(strings.TrimSuffix(strings.ToLower(host), ".")); err == nil {
		if !publicPushIP(addr) {
			return fmt.Errorf("push endpoint address %s is not public", addr.Unmap())
		}
		return nil
	}
	name := strings.TrimSuffix(strings.ToLower(host), ".")
	if name == "localhost" || strings.HasSuffix(name, ".localhost") || strings.HasSuffix(name, ".local") {
		return fmt.Errorf("push endpoint %q is a local name", host)
	}
	addrs, err := lookup(ctx, host)
	if err != nil || len(addrs) == 0 {
		// No local resolution: the proxy resolves the name and its egress policy bounds where the request goes.
		return nil
	}
	for _, a := range addrs {
		addr, ok := netip.AddrFromSlice(a.IP)
		if !ok || !publicPushIP(addr) {
			return fmt.Errorf("push endpoint %s resolves to a non-public address", host)
		}
	}
	return nil
}

func publicOnlyDialer() *net.Dialer {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	d.Control = func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return fmt.Errorf("push endpoint resolved to an invalid address %q", host)
		}
		if !publicPushIP(addr) {
			return fmt.Errorf("push endpoint address %s is not public", addr.Unmap())
		}
		return nil
	}
	return d
}

func publicPushIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsUnspecified() ||
		ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if ip.Is4() {
		return !(cgnat.Contains(ip) || benchmarking.Contains(ip) || reserved240.Contains(ip))
	}
	if nat64WellKnown.Contains(ip) || nat64Local.Contains(ip) {
		return false
	}
	if sixToFour.Contains(ip) {
		b := ip.As16()
		embedded := netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
		return publicPushIP(embedded)
	}
	return true
}
