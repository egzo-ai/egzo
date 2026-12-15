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
)

// The Web Push HTTP client: an endpoint is a URL a signed-in user gives the hub, so it must not become a way to make the hub reach
// private or metadata services. Requests are https only, redirects are never followed, and every connection is checked at dial time
// to a public unicast address (which also covers DNS rebinding).

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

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
	base := &http.Transport{
		Proxy:                 proxy,
		DialContext:           publicOnlyDialer().DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: &pushRoundTripper{base: base, proxy: proxy, lookup: lookup},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type pushRoundTripper struct {
	base   *http.Transport
	proxy  pushProxyFunc
	lookup lookupIPFunc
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
			// An intermediary dials the push service, so the dialer's Control hook only sees the proxy's address. Resolve and check
			// the endpoint's host before handing the request to the proxy instead. This is best effort: the proxy resolves the name
			// again when it connects.
			if err := checkPublicHost(req.Context(), t.lookup, req.URL.Hostname()); err != nil {
				return nil, err
			}
		}
	}
	return t.base.RoundTrip(req)
}

func checkPublicHost(ctx context.Context, lookup lookupIPFunc, host string) error {
	if addr, err := netip.ParseAddr(host); err == nil {
		if !publicPushIP(addr) {
			return fmt.Errorf("push endpoint address %s is not public", addr.Unmap())
		}
		return nil
	}
	addrs, err := lookup(ctx, host)
	if err != nil {
		return err
	}
	if len(addrs) == 0 {
		return fmt.Errorf("push endpoint %s has no addresses", host)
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
	return !(ip.Is4() && cgnat.Contains(ip))
}
