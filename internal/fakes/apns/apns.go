// Package apns is the fake APNs of §24.4: an HTTP/2 endpoint that checks token auth, answers as scripted (200,
// 400, 410, 429) and records every delivery.
package apns

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"github.com/golang-jwt/jwt/v5"
)

// Delivery is one accepted push.
type Delivery struct {
	Token      string
	Topic      string
	CollapseID string
	Payload    map[string]any
}

// Answer is a scripted answer for one device token.
type Answer struct {
	Status int
	Reason string
}

// Server is a running fake APNs.
type Server struct {
	*httptest.Server
	KeyID  string
	TeamID string
	KeyP8  string // the PEM of the provider key that the server accepts

	pub     *ecdsa.PublicKey
	mu      sync.Mutex
	answers map[string]Answer
	log     []Delivery
}

// New starts a fake APNs with a new provider key on a loopback port, with the test certificate of httptest.
func New() *Server {
	s := newServer()
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.EnableHTTP2 = true
	s.StartTLS()
	return s
}

// Serve starts a fake APNs on a listener with a server certificate (parley fake serve).
func Serve(l net.Listener, cert tls.Certificate) *Server {
	s := newServer()
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	_ = s.Listener.Close()
	s.Listener = l
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	s.EnableHTTP2 = true
	s.StartTLS()
	return s
}

func newServer() *Server {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		panic(err)
	}
	return &Server{KeyID: "KEY1234567", TeamID: "TEAM123456", pub: &key.PublicKey, answers: map[string]Answer{},
		KeyP8: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))}
}

// WrongKey returns a .p8 key that the fake refuses, for a wrong-credentials test.
func WrongKey() string { return newServer().KeyP8 }

// Answer scripts the answer for a device token.
func (s *Server) Answer(token string, a Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[token] = a
}

// Deliveries returns the accepted pushes.
func (s *Server) Deliveries() []Delivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Delivery(nil), s.log...)
}

func reason(w http.ResponseWriter, status int, r string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"reason": r})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.ProtoMajor != 2 {
		reason(w, http.StatusBadRequest, "BadProtocol")
		return
	}
	tok, ok := strings.CutPrefix(r.URL.Path, "/3/device/")
	if r.Method != http.MethodPost || !ok {
		reason(w, http.StatusNotFound, "BadPath")
		return
	}
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "bearer ")
	parsed, err := jwt.Parse(bearer, func(t *jwt.Token) (any, error) { return s.pub, nil }, jwt.WithValidMethods([]string{"ES256"}))
	if err != nil || parsed.Header["kid"] != s.KeyID {
		reason(w, http.StatusForbidden, "InvalidProviderToken")
		return
	}
	if iss, _ := parsed.Claims.GetIssuer(); iss != s.TeamID {
		reason(w, http.StatusForbidden, "InvalidProviderToken")
		return
	}
	if r.Header.Get("apns-topic") == "" {
		reason(w, http.StatusBadRequest, "MissingTopic")
		return
	}
	s.mu.Lock()
	a, scripted := s.answers[tok]
	s.mu.Unlock()
	if scripted && a.Status != http.StatusOK {
		reason(w, a.Status, a.Reason)
		return
	}
	if !scripted && strings.Trim(tok, "0") == "" {
		reason(w, http.StatusBadRequest, "BadDeviceToken")
		return
	}
	body, _ := io.ReadAll(r.Body)
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		reason(w, http.StatusBadRequest, "PayloadEmpty")
		return
	}
	s.mu.Lock()
	s.log = append(s.log, Delivery{Token: tok, Topic: r.Header.Get("apns-topic"), CollapseID: r.Header.Get("apns-collapse-id"), Payload: payload})
	s.mu.Unlock()
	w.Header().Set("apns-id", "00000000-0000-4000-8000-000000000001")
	w.WriteHeader(http.StatusOK)
}
