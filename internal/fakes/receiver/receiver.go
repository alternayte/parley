// Package receiver is the fake webhook receiver of §24.4: it records every request with its headers, fails on
// demand and verifies signatures.
package receiver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Request is one recorded call.
type Request struct {
	Path   string
	Header http.Header
	Body   []byte
	At     time.Time
	Status int // the answer the receiver gave
}

// Receiver records calls. The zero value is not usable; call New.
type Receiver struct {
	mu       sync.Mutex
	requests []Request
	fail     map[string]int // path prefix → status to answer; 0 = 200
	notify   chan struct{}
	Server   *httptest.Server
}

// New starts a receiver on a loopback port.
func New() *Receiver {
	r := &Receiver{fail: map[string]int{}, notify: make(chan struct{}, 1)}
	r.Server = httptest.NewServer(r)
	return r
}

// NewOnAll starts a receiver on every interface, so a container reaches it through host.docker.internal. It returns
// the port.
func NewOnAll() (*Receiver, int, error) {
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return nil, 0, err
	}
	r := &Receiver{fail: map[string]int{}, notify: make(chan struct{}, 1)}
	r.Server = httptest.NewUnstartedServer(r)
	_ = r.Server.Listener.Close()
	r.Server.Listener = l
	r.Server.Start()
	return r, l.Addr().(*net.TCPAddr).Port, nil
}

// URL returns the base URL of the receiver.
func (r *Receiver) URL() string { return r.Server.URL }

// Close stops the receiver.
func (r *Receiver) Close() { r.Server.Close() }

// Fail makes every call to a path with this prefix answer status; 0 makes it succeed again.
func (r *Receiver) Fail(prefix string, status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if status == 0 {
		delete(r.fail, prefix)
		return
	}
	r.fail[prefix] = status
}

// ServeHTTP records the call and answers.
// ServeTLS starts a receiver on a listener with a server certificate (parley fake serve).
func ServeTLS(l net.Listener, cert tls.Certificate) *Receiver {
	r := &Receiver{fail: map[string]int{}, notify: make(chan struct{}, 1)}
	r.Server = httptest.NewUnstartedServer(r)
	_ = r.Server.Listener.Close()
	r.Server.Listener = l
	r.Server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	r.Server.StartTLS()
	return r
}

func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(req.Body, 4<<20))
	status := http.StatusOK
	r.mu.Lock()
	for p, s := range r.fail {
		if strings.HasPrefix(req.URL.Path, p) {
			status = s
		}
	}
	r.requests = append(r.requests, Request{Path: req.URL.Path, Header: req.Header.Clone(), Body: body, At: time.Now(), Status: status})
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
	w.WriteHeader(status)
}

// Requests returns the calls to paths with this prefix, in order.
func (r *Receiver) Requests(prefix string) []Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Request
	for _, q := range r.requests {
		if strings.HasPrefix(q.Path, prefix) {
			out = append(out, q)
		}
	}
	return out
}

// Wait waits until cond holds for the calls of a prefix, or the timeout passes, and returns the calls.
func (r *Receiver) Wait(prefix string, timeout time.Duration, cond func([]Request) bool) ([]Request, bool) {
	deadline := time.After(timeout)
	for {
		got := r.Requests(prefix)
		if cond(got) {
			return got, true
		}
		select {
		case <-r.notify:
		case <-time.After(100 * time.Millisecond):
		case <-deadline:
			return r.Requests(prefix), false
		}
	}
}

// Verify checks the X-Parley-Signature of a call against a secret and a tolerance for the timestamp.
func Verify(secret string, q Request, tolerance time.Duration) bool {
	ts, err := strconv.ParseInt(q.Header.Get("X-Parley-Timestamp"), 10, 64)
	if err != nil || time.Since(time.Unix(ts, 0)).Abs() > tolerance {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10) + "."))
	mac.Write(q.Body)
	want := "v1=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(q.Header.Get("X-Parley-Signature")))
}

// NewTLSOnAll starts a receiver with TLS on every interface. Its certificate names host and is signed by a new
// private CA, whose PEM it returns, so a test trusts it only through the extra CA setting.
func NewTLSOnAll(host string) (*Receiver, int, []byte, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, 0, nil, err
	}
	now := time.Now()
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Parley test CA"}, NotBefore: now.Add(-time.Hour),
		NotAfter: now.Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, 0, nil, err
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, 0, nil, err
	}
	leafTpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, 0, nil, err
	}
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return nil, 0, nil, err
	}
	r := &Receiver{fail: map[string]int{}, notify: make(chan struct{}, 1)}
	r.Server = httptest.NewUnstartedServer(r)
	_ = r.Server.Listener.Close()
	r.Server.Listener = l
	r.Server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	r.Server.StartTLS()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	return r, l.Addr().(*net.TCPAddr).Port, caPEM, nil
}
