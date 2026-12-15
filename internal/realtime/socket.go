package realtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
)

// Close codes of Appendix C.2.
const (
	CloseRestart      = 1012
	CloseBadRequest   = 4000
	CloseAuthFailed   = 4001
	CloseForbidden    = 4003
	CloseRateLimit    = 4008
	CloseTooMany      = 4009
	CloseSlowConsumer = 4010
)

// Protocol limits (§8.1).
const (
	Subprotocol     = "parley.v1"
	AuthTimeout     = 5 * time.Second
	IdleTimeout     = 60 * time.Second
	HeartbeatS      = 25
	SendBufferItems = 1000
	SendBufferBytes = 1 << 20
	RecheckInterval = 30 * time.Second
)

// Socket is one client connection.
type Socket struct {
	hub     *Hub
	conn    *websocket.Conn
	id      string
	app     *apps.App
	user    ids.UserID
	apiKey  string
	token   string
	expires *time.Time

	out       chan []byte
	mu        sync.Mutex
	queued    int
	closeOnce sync.Once
	done      chan struct{} // closed when the socket starts to close
	written   chan struct{} // closed when the writer has sent the close frame
	closeCode int
	closeWhy  string
	limit     atomic.Int64
}

type clientFrame struct {
	Type     string          `json:"type"`
	APIKey   string          `json:"api_key"`
	Token    string          `json:"token"`
	Client   json.RawMessage `json:"client"`
	CID      string          `json:"cid"`
	ParentID string          `json:"parent_id"`
}

// The typing event types (Appendix C).
const (
	TypingStart = "typing.start"
	TypingStop  = "typing.stop"
)

// HealthCheck is the server's heartbeat frame; the client answers with its own health.check.
type HealthCheck struct {
	Type string `json:"type" enum:"health.check"`
}

// TokenExpiring tells the client to send a fresh token before exp (§8.1).
type TokenExpiring struct {
	Type string `json:"type" enum:"token.expiring"`
	Exp  int64  `json:"exp" doc:"Unix seconds when the current token expires"`
}

// ResyncRequired tells every client to reload its channels and history, then sync again.
type ResyncRequired struct {
	Type   string `json:"type" enum:"resync.required"`
	Reason string `json:"reason"`
}

// ConnectionOK is the first server frame of an authenticated socket.
type ConnectionOK struct {
	Type         string                    `json:"type" enum:"connection.ok"`
	ConnectionID string                    `json:"connection_id"`
	User         disclosure.ParticipantRef `json:"user"`
	ServerTime   time.Time                 `json:"server_time"`
	HeartbeatS   int                       `json:"heartbeat_s"`
	Cursor       string                    `json:"cursor"`
}

func (ConnectionOK) parleyPayload() {}

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ServeHTTP upgrades GET /v1/connect to a WebSocket (§8.1).
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.Draining() {
		// A stopping node takes no new sockets; the client reconnects, through a balancer to another node.
		w.Header().Set("Retry-After", "1")
		http.Error(w, "the node is stopping", http.StatusServiceUnavailable)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Subprotocol}, InsecureSkipVerify: true})
	if err != nil {
		return
	}
	conn.SetReadLimit(-1) // frame size is checked below, so the close code is 4000
	s := &Socket{hub: h, conn: conn, id: newID(), out: make(chan []byte, SendBufferItems), done: make(chan struct{}),
		written: make(chan struct{})}
	go s.writer()
	s.serve(r.Context(), r.Header.Get("Origin"))
}

func (s *Socket) serve(parent context.Context, origin string) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	defer cancel()
	defer func() { <-s.written }() // the reader stays alive until the close handshake ends
	defer s.close(int(websocket.StatusNormalClosure), "")

	authWait, idle := AuthTimeout, IdleTimeout
	if s.hub.AuthWait > 0 {
		authWait = s.hub.AuthWait
	}
	if s.hub.Idle > 0 {
		idle = s.hub.Idle
	}
	s.limit.Store(64 * 1024)
	frames := make(chan frameResult)
	go s.reader(ctx, frames)

	var first []byte
	select {
	case r := <-frames:
		if r.err != nil {
			if errors.Is(r.err, errTooLarge) {
				s.close(CloseBadRequest, "frame too large")
			}
			return
		}
		first = r.b
	case <-time.After(authWait):
		s.close(CloseBadRequest, "no auth frame in 5 s")
		return
	}
	var f clientFrame
	if json.Unmarshal(first, &f) != nil || f.Type != "auth" {
		s.close(CloseBadRequest, "the first frame must be auth")
		return
	}
	p, err := s.hub.Auth.Authenticate(ctx, f.APIKey, f.Token)
	if err != nil {
		if errors.Is(err, auth.ErrForbidden) {
			s.close(CloseForbidden, "user deactivated or app suspended")
		} else {
			s.close(CloseAuthFailed, "authentication failed")
		}
		return
	}
	if p.Server {
		s.close(CloseAuthFailed, "a server token cannot open a socket")
		return
	}
	if origin != "" && !slices.Contains(p.App.Settings.AllowedOrigins, origin) {
		s.close(CloseForbidden, "origin not allowed")
		return
	}
	if banned, err := s.hub.appBanned(ctx, p.App.ID(), p.UserID); err != nil {
		s.close(CloseRestart, "the server failed; reconnect")
		return
	} else if banned {
		s.close(CloseForbidden, "banned in this app")
		return
	}
	s.app, s.user, s.apiKey, s.token, s.expires = p.App, p.UserID, f.APIKey, f.Token, p.Claims.Expires
	limits := p.App.Settings.Limits
	if err := s.hub.register(s, limits.SocketsPerUser); errors.Is(err, errDraining) {
		s.close(CloseRestart, "server restart")
		return
	} else if err != nil {
		s.close(CloseTooMany, err.Error())
		return
	}
	defer s.hub.unregister(s)

	ok := ConnectionOK{Type: "connection.ok", ConnectionID: s.id, User: disclosure.ResolveApp(channels.Profile(p.User)),
		ServerTime: time.Now().UTC(), HeartbeatS: HeartbeatS}
	if s.hub.Tailer != nil {
		ok.Cursor = s.hub.Tailer.Cursor().Encode()
	}
	s.sendJSON(ok)

	go s.watch(ctx)

	s.limit.Store(int64(limits.FrameBytes))
	perSecond := limits.FramesPerSecond
	window, count := time.Now(), 0
	idleTimer := time.NewTimer(idle)
	defer idleTimer.Stop()
	for {
		var b []byte
		select {
		case <-s.done:
			return
		case <-idleTimer.C:
			s.close(CloseBadRequest, "no frame in 60 s")
			return
		case r := <-frames:
			if errors.Is(r.err, errTooLarge) {
				s.close(CloseBadRequest, "frame too large")
				return
			}
			if r.err != nil {
				return
			}
			b = r.b
		}
		idleTimer.Reset(idle)
		if time.Since(window) >= time.Second {
			window, count = time.Now(), 0
		}
		count++
		if count > perSecond {
			s.close(CloseRateLimit, "too many frames")
			return
		}
		var f clientFrame
		if json.Unmarshal(b, &f) != nil {
			s.close(CloseBadRequest, "bad frame")
			return
		}
		switch f.Type {
		case "ping":
			s.sendJSON(HealthCheck{Type: "health.check"})
		case "auth.refresh":
			np, err := s.hub.Auth.Authenticate(ctx, s.apiKey, f.Token)
			if err != nil || np.Server || np.UserID != s.user {
				s.close(CloseAuthFailed, "refresh failed")
				return
			}
			s.mu.Lock()
			s.token, s.expires = f.Token, np.Claims.Expires
			s.mu.Unlock()
		case TypingStart, TypingStop:
			if f.CID == "" || len(f.CID) > 130 || len(f.ParentID) > 36 {
				s.close(CloseBadRequest, "typing needs a cid")
				return
			}
			s.hub.clientTyping(ctx, s, f.CID, f.ParentID, f.Type == TypingStart)
		default:
			s.close(CloseBadRequest, "unknown frame type")
			return
		}
	}
}

var errTooLarge = errors.New("frame too large")

type frameResult struct {
	b   []byte
	err error
}

// reader reads frames until the connection ends. Timeouts live in serve: a read context that ends
// would drop the connection without a close frame, and the client would never see the close code.
func (s *Socket) reader(ctx context.Context, out chan<- frameResult) {
	for {
		b, err := s.readFrame(ctx)
		select {
		case out <- frameResult{b, err}:
		case <-s.done:
			return
		}
		if err != nil {
			return
		}
	}
}

func (s *Socket) readFrame(ctx context.Context) ([]byte, error) {
	typ, rd, err := s.conn.Reader(ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageText {
		return nil, errors.New("binary frame")
	}
	limit := s.limit.Load()
	b, err := io.ReadAll(io.LimitReader(rd, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errTooLarge
	}
	return b, nil
}

// watch sends token.expiring, closes expired sockets and re-checks revocation (§8.1).
func (s *Socket) watch(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	warned := time.Time{}
	lastCheck := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		case now := <-tick.C:
			s.mu.Lock()
			exp, token := s.expires, s.token
			s.mu.Unlock()
			if exp != nil {
				if now.After(*exp) {
					s.close(CloseAuthFailed, "token expired")
					return
				}
				if exp.Sub(now) <= 60*time.Second && !warned.Equal(*exp) {
					warned = *exp
					s.sendJSON(TokenExpiring{Type: "token.expiring", Exp: exp.Unix()})
				}
			}
			if now.Sub(lastCheck) >= RecheckInterval {
				lastCheck = now
				_, err := s.hub.Auth.Authenticate(ctx, s.apiKey, token)
				if err == nil {
					var banned bool
					if banned, err = s.hub.appBanned(ctx, s.app.ID(), s.user); err == nil && banned {
						err = auth.ErrForbidden
					}
				}
				switch {
				case err == nil:
				case errors.Is(err, auth.ErrForbidden):
					s.close(CloseForbidden, "access removed")
					return
				case errors.Is(err, auth.ErrUnauthenticated):
					s.close(CloseAuthFailed, "token revoked")
					return
				default:
					// The database is out of reach: keep the socket and check again soon (§8.2 outages).
					lastCheck = now.Add(-RecheckInterval + 5*time.Second)
				}
			}
		}
	}
}

func (s *Socket) sendJSON(v any) {
	b, err := json.Marshal(v)
	if err == nil {
		s.send(b)
	}
}

// send queues a frame. A full buffer closes the socket with 4010 (§8.2 slow consumers).
func (s *Socket) send(frame []byte) {
	s.mu.Lock()
	if s.queued+len(frame) > SendBufferBytes {
		s.mu.Unlock()
		s.close(CloseSlowConsumer, "slow consumer")
		return
	}
	select {
	case s.out <- frame:
		s.queued += len(frame)
		s.mu.Unlock()
	default:
		s.mu.Unlock()
		s.close(CloseSlowConsumer, "slow consumer")
	}
}

// WriteTimeout bounds one frame write. A client that reads nothing for this long loses its connection.
const WriteTimeout = 30 * time.Second

// writer owns every write to the connection, the close frame included, so a close code reaches a client that
// stopped reading once it reads again (4010). It ends after the close frame.
func (s *Socket) writer() {
	defer close(s.written)
	for {
		select {
		case <-s.done:
			s.writeClose()
			return
		default:
		}
		select {
		case <-s.done:
			s.writeClose()
			return
		case b := <-s.out:
			s.mu.Lock()
			s.queued -= len(b)
			s.mu.Unlock()
			wctx, cancel := context.WithTimeout(context.Background(), WriteTimeout)
			err := s.conn.Write(wctx, websocket.MessageText, b)
			cancel()
			if err != nil {
				s.close(int(websocket.StatusGoingAway), "write failed")
				_ = s.conn.CloseNow()
				return
			}
		}
	}
}

func (s *Socket) writeClose() {
	reason := s.closeWhy
	if len(reason) > 120 {
		reason = reason[:120]
	}
	_ = s.conn.Close(websocket.StatusCode(s.closeCode), strings.TrimSpace(reason))
}

// close starts to close the socket with a code. The writer sends the close frame after the frame it is writing.
func (s *Socket) close(code int, reason string) {
	s.closeOnce.Do(func() {
		s.closeCode, s.closeWhy = code, reason
		close(s.done)
	})
}
