// Package fcm is the fake FCM of §24.4: an OAuth token endpoint for a service account and the HTTP v1 send API, with
// scripted UNREGISTERED and quota errors.
package fcm

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Delivery is one accepted message.
type Delivery struct {
	Project string
	Message map[string]any
	Body    []byte // the request body as sent
	At      time.Time
}

// Server is a running fake FCM. URL serves both the token endpoint (/token) and the send API.
type Server struct {
	*httptest.Server
	ProjectID string

	key     *rsa.PrivateKey
	mu      sync.Mutex
	errors  map[string]string // token → error code
	log     []Delivery
	granted map[string]bool
}

// New starts a fake FCM for one project on a loopback port.
func New() *Server {
	s := newServer()
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// Serve starts a fake FCM on a listener (parley fake serve).
func Serve(l net.Listener) *Server {
	s := newServer()
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	_ = s.Listener.Close()
	s.Listener = l
	s.Start()
	return s
}

func newServer() *Server {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return &Server{ProjectID: "parley-test", key: key, errors: map[string]string{}, granted: map[string]bool{}}
}

// ServiceAccount returns the JSON key file of the service account that the fake accepts. A wrong one has a key
// that the fake refuses.
func (s *Server) ServiceAccount(wrong bool) []byte {
	key := s.key
	if wrong {
		var err error
		if key, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		panic(err)
	}
	b, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": s.ProjectID, "private_key_id": "k1",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "push@" + s.ProjectID + ".iam.gserviceaccount.test", "token_uri": "https://oauth2.example.invalid/token"})
	return b
}

// Fail scripts an error code (UNREGISTERED, QUOTA_EXCEEDED) for a registration token.
func (s *Server) Fail(token, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errors[token] = code
}

// Deliveries returns the accepted messages.
func (s *Server) Deliveries() []Delivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Delivery(nil), s.log...)
}

func fail(w http.ResponseWriter, status int, st, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	e := map[string]any{"code": status, "status": st, "message": code}
	if code != "" {
		e["details"] = []map[string]string{{"@type": "type.googleapis.com/google.firebase.fcm.v1.FcmError", "errorCode": code}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": e})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/token" {
		_ = r.ParseForm()
		t, err := jwt.Parse(r.PostForm.Get("assertion"), func(*jwt.Token) (any, error) { return &s.key.PublicKey, nil },
			jwt.WithValidMethods([]string{"RS256"}))
		if err != nil || r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Invalid JWT Signature."}`))
			return
		}
		if scope, _ := t.Claims.(jwt.MapClaims)["scope"].(string); !strings.Contains(scope, "firebase.messaging") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		tok := "fake-access-" + rand.Text()
		s.mu.Lock()
		s.granted[tok] = true
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": 3600})
		return
	}
	project, ok := strings.CutPrefix(r.URL.Path, "/v1/projects/")
	project, ok2 := strings.CutSuffix(project, "/messages:send")
	if !ok || !ok2 || r.Method != http.MethodPost {
		fail(w, http.StatusNotFound, "NOT_FOUND", "")
		return
	}
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	granted := s.granted[bearer]
	s.mu.Unlock()
	if !granted {
		fail(w, http.StatusUnauthorized, "UNAUTHENTICATED", "")
		return
	}
	if project != s.ProjectID {
		fail(w, http.StatusForbidden, "PERMISSION_DENIED", "SENDER_ID_MISMATCH")
		return
	}
	var body struct {
		Message      map[string]any `json:"message"`
		ValidateOnly bool           `json:"validate_only"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err := json.Unmarshal(raw, &body); err != nil || body.Message == nil {
		fail(w, http.StatusBadRequest, "INVALID_ARGUMENT", "INVALID_ARGUMENT")
		return
	}
	tok, _ := body.Message["token"].(string)
	s.mu.Lock()
	code := s.errors[tok]
	s.mu.Unlock()
	switch code {
	case "UNREGISTERED":
		fail(w, http.StatusNotFound, "NOT_FOUND", code)
		return
	case "QUOTA_EXCEEDED":
		fail(w, http.StatusTooManyRequests, "RESOURCE_EXHAUSTED", code)
		return
	}
	if !body.ValidateOnly {
		s.mu.Lock()
		s.log = append(s.log, Delivery{Project: project, Message: body.Message, Body: raw, At: time.Now()})
		s.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"name": "projects/" + project + "/messages/1"})
}
