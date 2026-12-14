// Package outbound is the guard for every connection that Parley opens to an address that a customer or a user
// controls (SI-12): webhooks, the before-send hook, URL enrichment, preview images, JWKS and SMTP overrides.
package outbound

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
)

// ErrRefused means the guard refused the target address.
var ErrRefused = errors.New("outbound connection refused")

// Cloud metadata addresses stay refused even when private networks are allowed.
var metadata = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"), // AWS, GCP, Azure, OpenStack
	netip.MustParseAddr("169.254.170.2"),   // AWS ECS task metadata
	netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud
	netip.MustParseAddr("fd00:ec2::254"),   // AWS IPv6
}

var (
	cgnat     = netip.MustParsePrefix("100.64.0.0/10")
	thisNet   = netip.MustParsePrefix("0.0.0.0/8")
	benchmark = netip.MustParsePrefix("198.18.0.0/15")
	reserved  = netip.MustParsePrefix("240.0.0.0/4")
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
)

// Guard checks and dials outbound addresses.
type Guard struct {
	// AllowPrivate allows loopback, private, link-local and CGNAT addresses (PARLEY_ALLOW_PRIVATE_NETWORKS).
	AllowPrivate bool
	// Lookup resolves a host name; nil uses the system resolver. Tests inject a resolver here (§24.4).
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial opens a connection to a checked IP literal and port; nil uses a net.Dialer. Tests route it to fixtures.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// RootCAs replaces the system roots when set: the system roots plus PARLEY_EXTRA_CA_FILE, or the fixture CA.
	RootCAs *x509.CertPool
	// Proxy picks the proxy for a target URL (HTTP_PROXY, HTTPS_PROXY, NO_PROXY), or nil for none (C-07).
	Proxy func(*url.URL) (*url.URL, error)

	proxies sync.Map // host:port of the proxies in use: dialled without the check
}

// ProxyFromConfig returns the proxy function of the proxy variables, or nil when none is set.
func ProxyFromConfig(httpProxy, httpsProxy, noProxy string) func(*url.URL) (*url.URL, error) {
	if httpProxy == "" && httpsProxy == "" {
		return nil
	}
	return (&httpproxy.Config{HTTPProxy: httpProxy, HTTPSProxy: httpsProxy, NoProxy: noProxy}).ProxyFunc()
}

// RootPool returns the system roots plus the certificates of a PEM file, or nil (the system roots) for no file.
func RootPool(extraFile string) (*x509.CertPool, error) {
	if extraFile == "" {
		return nil, nil
	}
	pemData, err := os.ReadFile(extraFile)
	if err != nil {
		return nil, fmt.Errorf("PARLEY_EXTRA_CA_FILE: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pemData) {
		return nil, fmt.Errorf("PARLEY_EXTRA_CA_FILE %s holds no PEM certificate", extraFile)
	}
	return pool, nil
}

// Check reports why an address is refused, or nil.
func (g *Guard) Check(a netip.Addr) error {
	a = a.Unmap()
	if nat64.Contains(a) {
		// An IPv4 address embedded in a NAT64 prefix is checked as that address.
		b := a.As16()
		a = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	}
	for _, m := range metadata {
		if a == m {
			return fmt.Errorf("%w: %s is a cloud metadata address", ErrRefused, a)
		}
	}
	switch {
	case !a.IsValid(), a.IsUnspecified(), a.IsMulticast(), a.IsInterfaceLocalMulticast(), thisNet.Contains(a), reserved.Contains(a),
		a == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return fmt.Errorf("%w: %s is not a unicast address", ErrRefused, a)
	}
	if g.AllowPrivate {
		return nil
	}
	switch {
	case a.IsLoopback(), a.IsPrivate(), a.IsLinkLocalUnicast(), cgnat.Contains(a), benchmark.Contains(a):
		return fmt.Errorf("%w: %s is a loopback, private, link-local or CGNAT address", ErrRefused, a)
	}
	return nil
}

// Resolve returns the addresses of a host after the check. Every address must pass: a name that also points to a
// refused address is refused as a whole.
func (g *Guard) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		if err := g.Check(a); err != nil {
			return nil, err
		}
		return []netip.Addr{a}, nil
	}
	var addrs []netip.Addr
	var err error
	if g.Lookup != nil {
		addrs, err = g.Lookup(ctx, host)
	} else {
		addrs, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("resolve %s: no addresses", host)
	}
	for _, a := range addrs {
		if err := g.Check(a); err != nil {
			return nil, fmt.Errorf("%s: %w", host, err)
		}
	}
	return addrs, nil
}

// DialContext resolves and checks the host, then connects to a checked IP literal, so a second DNS answer cannot
// change the target (no DNS rebinding).
func (g *Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if _, ok := g.proxies.Load(addr); ok {
		// The operator's proxy: Client checked the target of the request before it chose the proxy.
		d := &net.Dialer{Timeout: 5 * time.Second}
		return d.DialContext(ctx, network, addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	addrs, err := g.Resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	dial := g.Dial
	if dial == nil {
		d := &net.Dialer{Timeout: 5 * time.Second}
		dial = d.DialContext
	}
	var last error
	for _, a := range addrs {
		c, err := dial(ctx, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

// Client returns an HTTP client whose every connection, redirects included, passes the guard. Through a proxy,
// the guard resolves and checks the target host of each request before it is sent; the proxy resolves the name
// again, so the proxy must refuse private addresses as well (docs/security.md).
func (g *Guard) Client(timeout time.Duration, maxRedirects int) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 g.proxyFor,
			DialContext:           g.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          20,
			IdleConnTimeout:       30 * time.Second,
			TLSHandshakeTimeout:   5 * time.Second,
			TLSClientConfig:       &tls.Config{RootCAs: g.RootCAs, MinVersion: tls.VersionTLS12},
			ResponseHeaderTimeout: timeout,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return fmt.Errorf("more than %d redirects", maxRedirects)
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("redirect to scheme %q", req.URL.Scheme)
			}
			return nil
		},
	}
}

// proxyFor is the Proxy of the client transport: it checks the target, then names the proxy.
func (g *Guard) proxyFor(req *http.Request) (*url.URL, error) {
	if g.Proxy == nil {
		return nil, nil
	}
	p, err := g.Proxy(req.URL)
	if err != nil || p == nil {
		return nil, err
	}
	if _, err := g.Resolve(req.Context(), req.URL.Hostname()); err != nil {
		return nil, err
	}
	port := p.Port()
	if port == "" {
		port = map[string]string{"https": "443", "socks5": "1080"}[p.Scheme]
		if port == "" {
			port = "80"
		}
	}
	g.proxies.Store(net.JoinHostPort(p.Hostname(), port), struct{}{})
	return p, nil
}

// Describe turns an outbound call error into one plain sentence for the deliveries log and test results.
func Describe(err error) string {
	if err == nil {
		return ""
	}
	var cert *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var host x509.HostnameError
	var opErr *net.OpError
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, ErrRefused):
		return "The outbound guard refused the address: " + err.Error()
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return "The receiver did not answer in time."
	case errors.As(err, &unknown), errors.As(err, &host), errors.As(err, &cert):
		return "TLS failed: " + err.Error()
	case errors.As(err, &dnsErr):
		return "The host name does not resolve: " + dnsErr.Name
	case errors.As(err, &opErr):
		return "The connection failed: " + opErr.Err.Error()
	}
	return err.Error()
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}
