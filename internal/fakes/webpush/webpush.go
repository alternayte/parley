// Package webpush is the Web Push mock of §24.4: a push service that records deliveries, decrypts them with the
// subscription keys it made (RFC 8291) and answers 404 or 410 on demand.
package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Delivery is one decrypted push.
type Delivery struct {
	Subscription string
	Payload      map[string]any
	Urgency      string
}

type sub struct {
	key  *ecdh.PrivateKey
	auth []byte
}

// Server is a running push service.
type Server struct {
	*httptest.Server
	// Base is the address in subscription endpoints; default the server URL.
	Base    string
	mu      sync.Mutex
	subs    map[string]sub
	answers map[string]int
	log     []Delivery
}

// New starts the mock on a loopback port.
func New() *Server {
	s := &Server{subs: map[string]sub{}, answers: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	s.Base = s.URL
	return s
}

// Serve starts the mock on a listener; base is the address that browsers' subscriptions name (parley fake serve).
func Serve(l net.Listener, base string) *Server {
	s := &Server{subs: map[string]sub{}, answers: map[string]int{}, Base: base}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	_ = s.Listener.Close()
	s.Listener = l
	s.Start()
	return s
}

// Subscribe makes a browser subscription with its own keys and returns its ID and the PushSubscription JSON object.
func (s *Server) Subscribe() (string, map[string]any) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	id := rand.Text()
	s.mu.Lock()
	s.subs[id] = sub{key: key, auth: auth}
	s.mu.Unlock()
	return id, map[string]any{"endpoint": s.Base + "/push/" + id, "keys": map[string]string{
		"p256dh": base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		"auth":   base64.RawURLEncoding.EncodeToString(auth)}}
}

// Answer makes the service answer a status (404, 410) for a subscription.
func (s *Server) Answer(id string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[id] = status
}

// Deliveries returns the decrypted pushes.
func (s *Server) Deliveries() []Delivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Delivery(nil), s.log...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutPrefix(r.URL.Path, "/push/")
	s.mu.Lock()
	sb, known := s.subs[id]
	status := s.answers[id]
	s.mu.Unlock()
	if !ok || !known || r.Method != http.MethodPost {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") || r.Header.Get("Content-Encoding") != "aes128gcm" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 8192))
	plain, err := decrypt(sb, body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(plain, &payload); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.log = append(s.log, Delivery{Subscription: id, Payload: payload, Urgency: r.Header.Get("Urgency")})
	s.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
}

func hmacSum(key []byte, parts ...[]byte) []byte {
	m := hmac.New(sha256.New, key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

// decrypt opens one aes128gcm record (RFC 8188) with the keys of RFC 8291.
func decrypt(sb sub, body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("short body")
	}
	salt := body[:16]
	_ = binary.BigEndian.Uint32(body[16:20])
	idlen := int(body[20])
	if len(body) < 21+idlen {
		return nil, errors.New("short key id")
	}
	senderPub, err := ecdh.P256().NewPublicKey(body[21 : 21+idlen])
	if err != nil {
		return nil, err
	}
	record := body[21+idlen:]
	secret, err := sb.key.ECDH(senderPub)
	if err != nil {
		return nil, err
	}
	prkKey := hmacSum(sb.auth, secret)
	keyInfo := append(append([]byte("WebPush: info\x00"), sb.key.PublicKey().Bytes()...), senderPub.Bytes()...)
	ikm := hmacSum(prkKey, keyInfo, []byte{1})
	prk := hmacSum(salt, ikm)
	cek := hmacSum(prk, []byte("Content-Encoding: aes128gcm\x00"), []byte{1})[:16]
	nonce := hmacSum(prk, []byte("Content-Encoding: nonce\x00"), []byte{1})[:12]
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, record, nil)
	if err != nil {
		return nil, err
	}
	end := len(plain)
	for end > 0 && plain[end-1] == 0 {
		end--
	}
	if end == 0 || plain[end-1] != 2 {
		return nil, errors.New("no padding delimiter")
	}
	return plain[:end-1], nil
}
