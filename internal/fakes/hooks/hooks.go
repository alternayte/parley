// Package hooks is the scriptable before-send hook server of §24.4: allow, reject, rewrite, slow and 500.
package hooks

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

// Script is how the server answers the next calls.
type Script struct {
	Mode    string         // allow, reject, rewrite, slow, error
	Reason  string         // reject
	Message map[string]any // rewrite: the message fields to send back
	Delay   time.Duration  // slow
}

// Server records the bodies it receives and answers by its script.
type Server struct {
	mu     sync.Mutex
	script Script
	bodies [][]byte
	header []http.Header
	*httptest.Server
}

// New starts a hook server that allows every message.
func New() *Server {
	s := &Server{script: Script{Mode: "allow"}}
	s.Server = httptest.NewServer(s)
	return s
}

// Set changes the script.
func (s *Server) Set(sc Script) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.script = sc
}

// Calls returns the number of calls so far.
func (s *Server) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

// Last returns the body and headers of the last call.
func (s *Server) Last() ([]byte, http.Header) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.bodies) == 0 {
		return nil, nil
	}
	return s.bodies[len(s.bodies)-1], s.header[len(s.header)-1]
}

// ServeHTTP answers one call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.bodies = append(s.bodies, b)
	s.header = append(s.header, r.Header.Clone())
	sc := s.script
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch sc.Mode {
	case "reject":
		_ = json.NewEncoder(w).Encode(map[string]any{"action": "reject", "reason": sc.Reason})
	case "rewrite":
		_ = json.NewEncoder(w).Encode(map[string]any{"action": "rewrite", "message": sc.Message})
	case "slow":
		select {
		case <-time.After(sc.Delay):
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"action": "allow"})
	case "error":
		w.WriteHeader(http.StatusInternalServerError)
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"action": "allow"})
	}
}
