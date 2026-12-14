// Package web is the fixture web server of §24.4: docs.test, big.test, meta.test, rebind.test and track.test
// through a test DNS resolver that the outbound guard takes.
package web

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// The public-looking addresses of the fixture names (TEST-NET-3), and the refused ones.
var names = map[string][]netip.Addr{
	"docs.test":   {netip.MustParseAddr("203.0.113.10")},
	"big.test":    {netip.MustParseAddr("203.0.113.11")},
	"track.test":  {netip.MustParseAddr("203.0.113.12")},
	"meta.test":   {netip.MustParseAddr("169.254.169.254")},
	"rebind.test": {netip.MustParseAddr("203.0.113.13"), netip.MustParseAddr("127.0.0.1")},
}

// Server serves the fixture sites over TLS.
type Server struct {
	srv  *httptest.Server
	pool *x509.CertPool

	mu       sync.Mutex
	requests []string // host + path of every request
	dialed   []string // every address the guard dialed
}

// DocsPage is the page of https://docs.test/a.
const DocsPage = `<!doctype html><html><head><title>Fallback title</title>
<meta property="og:title" content="Docs page A">
<meta property="og:description" content="What page A says.">
<meta property="og:image" content="https://docs.test/a.png">
<meta property="og:site_name" content="Docs">
</head><body>A</body></html>`

// Start starts the server; Close stops it.
func Start() (*Server, error) {
	s := &Server{}
	cert, pool, err := certificate()
	if err != nil {
		return nil, err
	}
	s.pool = pool
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	s.srv.StartTLS()
	return s, nil
}

// Close stops the server.
func (s *Server) Close() { s.srv.Close() }

// RootCAs trusts the fixture certificate.
func (s *Server) RootCAs() *x509.CertPool { return s.pool }

// Lookup is the test DNS resolver.
func (s *Server) Lookup(_ context.Context, host string) ([]netip.Addr, error) {
	if a, ok := names[strings.ToLower(host)]; ok {
		return a, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

// Dial connects every dial to a fixture address to the server, and records the address.
func (s *Server) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	s.mu.Lock()
	s.dialed = append(s.dialed, addr)
	s.mu.Unlock()
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(host, "203.0.113.") {
		return nil, fmt.Errorf("the fixture network has no host %s", host)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, s.srv.Listener.Addr().String())
}

// Requests returns the host and path of every request so far.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

// Dialed returns every address the guard dialed.
func (s *Server) Dialed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.dialed...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	host, _, _ := strings.Cut(r.Host, ":")
	s.mu.Lock()
	s.requests = append(s.requests, host+r.URL.Path)
	s.mu.Unlock()
	switch host {
	case "docs.test":
		if strings.HasSuffix(r.URL.Path, ".png") {
			// The preview image carries EXIF with the photographer's name, which the media proxy must remove.
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(ExifJPEG)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(DocsPage))
	case "big.test":
		// 2 MB of HTML with the OpenGraph tags after the 1 MB limit.
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><html><head><!-- " + strings.Repeat("x", 2<<20) + " -->" +
			`<meta property="og:title" content="Too big"></head></html>`))
	case "track.test":
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngPixel)
	default:
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><meta property="og:title" content="Should not be reached"></head></html>`))
	}
}

// pngPixel is a 1×1 PNG.
var pngPixel = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
	0x0d, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82}

func certificate() (tls.Certificate, *x509.CertPool, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	dns := make([]string, 0, len(names))
	for n := range names {
		dns = append(dns, n)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fixture web"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true, DNSNames: dns,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool, nil
}
