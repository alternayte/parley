package realtime

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5/middleware"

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

	// An idle socket holds one goroutine (serve) and no send buffer (NFR-003): the queue grows only when frames
	// wait, and a writer goroutine runs only while there is something to write.
	mu      sync.Mutex
	queue   [][]byte
	queued  int
	writing bool // a writer goroutine runs; after the close frame it stays true, so no writer starts again
	closeBy time.Time
	ctx     context.Context

	watchMu    sync.Mutex
	watchTimer *time.Timer
	watchState watchState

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
	conn, err := websocket.Accept(smallBuffers{w}, r, &websocket.AcceptOptions{Subprotocols: []string{Subprotocol}, InsecureSkipVerify: true})
	if err != nil {
		return
	}
	conn.SetReadLimit(-1) // frame size is checked below, so the close code is 4000
	s := &Socket{hub: h, conn: conn, id: newID(), done: make(chan struct{}), written: make(chan struct{})}
	// The socket outlives the request: its context keeps only the request ID, so the request can be freed.
	s.ctx = context.WithValue(context.Background(), middleware.RequestIDKey, middleware.GetReqID(r.Context()))
	limits, ok := s.open(r.Header.Get("Origin"))
	if !ok {
		s.close(int(websocket.StatusNormalClosure), "")
		<-s.written
		return
	}
	// The handler returns, so its deep stack and the request are freed; a fresh goroutine reads the socket from here
	// on. An idle socket then holds one shallow goroutine and no send buffer (NFR-003).
	go s.serve(limits)
}

// Socket buffer sizes. net/http hands each hijacked connection a 4 KiB reader and a 4 KiB writer, which the WebSocket
// connection keeps for its life. Client frames are small (auth, ping, typing), and the writer passes a frame larger
// than its buffer straight to the connection, so smaller buffers cost few extra system calls (NFR-003).
const (
	socketReadBuffer  = 1 << 10
	socketWriteBuffer = 2 << 10
)

// smallBuffers gives the WebSocket library smaller buffers on hijack. It keeps the bytes that net/http read ahead,
// such as an auth frame that came with the upgrade request.
type smallBuffers struct{ http.ResponseWriter }

func (w smallBuffers) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w smallBuffers) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	if err := brw.Flush(); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	rd := bufio.NewReaderSize(conn, socketReadBuffer)
	if n := brw.Reader.Buffered(); n > 0 {
		// The library keeps only what is in the reader's buffer: it resets the reader to the bare connection. So the
		// bytes read ahead go into the buffer, not behind it. Peek returns them from the bytes.Reader in one read and
		// never waits on the connection.
		ahead, _ := brw.Peek(n)
		rd = bufio.NewReaderSize(io.MultiReader(bytes.NewReader(bytes.Clone(ahead)), conn), max(socketReadBuffer, n))
		if _, err := rd.Peek(n); err != nil {
			_ = conn.Close()
			return nil, nil, err
		}
	}
	return conn, bufio.NewReadWriter(rd, bufio.NewWriterSize(conn, socketWriteBuffer)), nil
}

// open reads the auth frame, authenticates the socket, registers it and sends connection.ok. On false the socket is
// closing. The auth and idle timeouts are timers that start the close: a read context that ends would
// drop the connection without a close frame, and the client would never see the close code. After the close starts,
// serve keeps reading, so the close handshake ends.
func (s *Socket) open(origin string) (apps.Limits, bool) {
	ctx := s.ctx
	var none apps.Limits
	authWait := AuthTimeout
	if s.hub.AuthWait > 0 {
		authWait = s.hub.AuthWait
	}
	s.limit.Store(64 * 1024)
	authTimer := time.AfterFunc(authWait, func() { s.close(CloseBadRequest, "no auth frame in 5 s") })
	first, err := s.readFrame(ctx)
	authTimer.Stop()
	if err != nil {
		if errors.Is(err, errTooLarge) {
			s.close(CloseBadRequest, "frame too large")
		}
		return none, false
	}
	if s.closing() {
		return none, false
	}
	var f clientFrame
	if json.Unmarshal(first, &f) != nil || f.Type != "auth" {
		s.close(CloseBadRequest, "the first frame must be auth")
		return none, false
	}
	p, err := s.hub.Auth.Authenticate(ctx, f.APIKey, f.Token)
	if err != nil {
		if errors.Is(err, auth.ErrForbidden) {
			s.close(CloseForbidden, "user deactivated or app suspended")
		} else {
			s.close(CloseAuthFailed, "authentication failed")
		}
		return none, false
	}
	if p.Server {
		s.close(CloseAuthFailed, "a server token cannot open a socket")
		return none, false
	}
	if origin != "" && !slices.Contains(p.App.Settings.AllowedOrigins, origin) {
		s.close(CloseForbidden, "origin not allowed")
		return none, false
	}
	if banned, err := s.hub.appBanned(ctx, p.App.ID(), p.UserID); err != nil {
		s.close(CloseRestart, "the server failed; reconnect")
		return none, false
	} else if banned {
		s.close(CloseForbidden, "banned in this app")
		return none, false
	}
	s.app, s.user, s.apiKey, s.token, s.expires = p.App, p.UserID, f.APIKey, f.Token, p.Claims.Expires
	limits := p.App.Settings.Limits
	if err := s.hub.register(s, limits.SocketsPerUser); errors.Is(err, errDraining) {
		s.close(CloseRestart, "server restart")
		return none, false
	} else if err != nil {
		s.close(CloseTooMany, err.Error())
		return none, false
	}

	ok := ConnectionOK{Type: "connection.ok", ConnectionID: s.id, User: disclosure.ResolveApp(channels.Profile(p.User)),
		ServerTime: time.Now().UTC(), HeartbeatS: HeartbeatS}
	if s.hub.Tailer != nil {
		ok.Cursor = s.hub.Tailer.Cursor().Encode()
	}
	s.sendJSON(ok)
	s.limit.Store(int64(limits.FrameBytes))
	return limits, true
}

// serve reads every frame of an open socket until the connection ends.
func (s *Socket) serve(limits apps.Limits) {
	ctx := s.ctx
	defer func() { <-s.written }()
	defer s.close(int(websocket.StatusNormalClosure), "")
	defer s.hub.unregister(s)
	defer func() {
		// The handler's recoverer no longer covers this goroutine.
		if v := recover(); v != nil {
			s.hub.log().Error("socket panic", "panic", v, "stack", string(debug.Stack()))
			s.close(CloseRestart, "the server failed; reconnect")
		}
	}()
	s.startWatch()
	defer s.stopWatch()
	idle := IdleTimeout
	if s.hub.Idle > 0 {
		idle = s.hub.Idle
	}
	perSecond := limits.FramesPerSecond
	window, count := time.Now(), 0
	idleTimer := time.AfterFunc(idle, func() { s.close(CloseBadRequest, "no frame in 60 s") })
	defer idleTimer.Stop()
	for {
		b, err := s.readFrame(ctx)
		if s.closing() {
			if err == nil {
				s.drain(ctx)
			}
			return
		}
		if errors.Is(err, errTooLarge) {
			s.close(CloseBadRequest, "frame too large")
			return
		}
		if err != nil {
			return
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
			s.watchTick()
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

// drain reads and drops frames after the close started, until the connection ends with the close handshake.
func (s *Socket) drain(ctx context.Context) {
	for {
		if _, err := s.readFrame(ctx); err != nil && !errors.Is(err, errTooLarge) {
			return
		}
	}
}

func (s *Socket) closing() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

var errTooLarge = errors.New("frame too large")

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

// watchState records the token checks (§8.1): the expiry that token.expiring went out for, and the next revocation
// check.
type watchState struct {
	warned    time.Time
	nextCheck time.Time
	stopped   bool
}

// startWatch arms the token watch. The first revocation check comes at a random point of the interval, so the checks
// of many sockets spread out.
func (s *Socket) startWatch() {
	s.watchMu.Lock()
	s.watchState.nextCheck = time.Now().Add(time.Second + time.Duration(mrand.Int64N(int64(RecheckInterval))))
	s.watchTimer = time.AfterFunc(time.Hour, s.watchTick)
	s.watchMu.Unlock()
	s.watchTick()
}

func (s *Socket) stopWatch() {
	s.watchMu.Lock()
	s.watchState.stopped = true
	s.watchTimer.Stop()
	s.watchMu.Unlock()
}

// watchTick sends token.expiring, closes expired sockets and re-checks revocation (§8.1), then sets its timer to the
// next of these. It runs on the timer's goroutine, or on serve after auth.refresh.
func (s *Socket) watchTick() {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	w := &s.watchState
	if w.stopped || s.closing() {
		return
	}
	s.mu.Lock()
	exp, token := s.expires, s.token
	s.mu.Unlock()
	now := time.Now()
	if exp != nil {
		if !now.Before(*exp) {
			s.close(CloseAuthFailed, "token expired")
			return
		}
		if !now.Before(exp.Add(-60*time.Second)) && !w.warned.Equal(*exp) {
			w.warned = *exp
			s.sendJSON(TokenExpiring{Type: "token.expiring", Exp: exp.Unix()})
		}
	}
	if !now.Before(w.nextCheck) {
		w.nextCheck = now.Add(RecheckInterval)
		_, err := s.hub.Auth.Authenticate(s.ctx, s.apiKey, token)
		if err == nil {
			var banned bool
			if banned, err = s.hub.appBanned(s.ctx, s.app.ID(), s.user); err == nil && banned {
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
			w.nextCheck = time.Now().Add(5 * time.Second)
		}
	}
	next := w.nextCheck
	if exp != nil {
		if w.warned.Equal(*exp) {
			next = minTime(next, *exp)
		} else {
			next = minTime(next, exp.Add(-60*time.Second))
		}
	}
	s.watchTimer.Reset(max(time.Until(next), 0))
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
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
	if s.closing() {
		// Only the frames queued before the close go out.
		s.mu.Unlock()
		return
	}
	if s.queued+len(frame) > SendBufferBytes {
		s.mu.Unlock()
		s.close(CloseSlowConsumer, "slow consumer")
		return
	}
	if len(s.queue) >= SendBufferItems {
		s.mu.Unlock()
		s.close(CloseSlowConsumer, "slow consumer")
		return
	}
	s.queue = append(s.queue, frame)
	s.queued += len(frame)
	start := !s.writing
	s.writing = true
	s.mu.Unlock()
	if start {
		go s.writer()
	}
}

// WriteTimeout bounds one frame write. A client that reads nothing for this long loses its connection.
const WriteTimeout = 30 * time.Second

// CloseFlush bounds the time that the frames queued before a close may take; then the close frame goes out.
const CloseFlush = 5 * time.Second

// writer owns every write to the connection while it runs, the close frame included, so a close code reaches a client
// that stopped reading once it reads again (4010). It writes the queued frames, oldest first, and ends when the queue
// is empty. After a close starts it still writes the frames queued before it, such as user.banned before 4003, within
// CloseFlush, and then the close frame. send and close start it; at most one runs.
func (s *Socket) writer() {
	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			s.queue = nil
			if s.closing() {
				s.mu.Unlock()
				s.writeClose()
				close(s.written)
				return
			}
			s.writing = false
			s.mu.Unlock()
			return
		}
		b := s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		s.queued -= len(b)
		deadline := time.Now().Add(WriteTimeout)
		if s.closing() {
			deadline = s.closeBy
		}
		s.mu.Unlock()
		wctx, cancel := context.WithDeadline(context.Background(), deadline)
		err := s.conn.Write(wctx, websocket.MessageText, b)
		cancel()
		if err != nil {
			_ = s.conn.CloseNow()
			s.mu.Lock()
			s.queue, s.queued = nil, 0
			s.mu.Unlock()
			s.close(int(websocket.StatusGoingAway), "write failed")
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
		s.mu.Lock()
		s.closeCode, s.closeWhy = code, reason
		s.closeBy = time.Now().Add(CloseFlush)
		if code == CloseSlowConsumer {
			// The client reads too slowly for its queue; only the close frame goes out.
			s.queue, s.queued = nil, 0
		}
		close(s.done)
		start := !s.writing
		s.writing = true
		s.mu.Unlock()
		if start {
			go s.writer()
		}
	})
}
