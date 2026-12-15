package app_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/testkit"
)

func members(list ...string) []map[string]string {
	out := make([]map[string]string, 0, len(list))
	for _, l := range list {
		out = append(out, map[string]string{"user_id": string(testkit.ID(l))})
	}
	return out
}

func TestSCN_RT_001_SocketAuthAndIdle(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "api", func(s *app.Server) { s.Hub.Idle = time.Second })

	start := time.Now()
	silent := dialSocket(t, n, "")
	if code := silent.closeCode(8 * time.Second); code != 4000 {
		t.Fatalf("no auth frame: close code %d, want 4000", code)
	}
	if took := time.Since(start); took < 4*time.Second {
		t.Fatalf("closed after %s, want about 5 s", took)
	}

	bad := dialSocket(t, n, "")
	bad.send(map[string]string{"type": "auth", "api_key": f.Acme.APIKey, "token": "not-a-token"})
	if code := bad.closeCode(3 * time.Second); code != 4001 {
		t.Fatalf("bad token: close code %d, want 4001", code)
	}

	ok := connect(t, n, f.Acme, testkit.ID("ana"))
	if code := ok.closeCode(3 * time.Second); code != 4000 {
		t.Fatalf("idle socket: close code %d, want 4000", code)
	}
}

func TestSCN_RT_002_EventsInOrderOnlyToMembers(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})

	ben := connect(t, n, f.Acme, testkit.ID("ben"))
	mallory := connect(t, n, f.Other, "mallory")
	ana := n.user(t, f.Acme, testkit.ID("ana"))

	var sent struct{ ID string }
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "hello"}).Decode(t, &sent)
	ana.must(http.StatusOK, "PATCH", "/v1/messages/"+sent.ID, map[string]any{"text": "hello again"})
	ana.must(http.StatusOK, "POST", "/v1/messages/"+sent.ID+"/reactions", map[string]any{"type": "like"})
	ana.must(http.StatusOK, "DELETE", "/v1/messages/"+sent.ID, nil)
	srv.must(http.StatusOK, "PATCH", "/v1/users/"+string(testkit.ID("ana")), map[string]any{"name": "Ana Q"})

	var got []string
	for len(got) < 5 {
		fr := ben.next(3 * time.Second)
		typ, _ := fr["type"].(string)
		switch typ {
		case "reaction.new":
			r := fr["reaction"].(map[string]any)
			counts := fr["message"].(map[string]any)["reaction_counts"].(map[string]any)
			if r["type"] != "like" || r["message_id"] != sent.ID || r["user"].(map[string]any)["id"] != string(testkit.ID("ana")) || counts["like"] != 1.0 {
				t.Fatalf("reaction.new carries %v", fr)
			}
			got = append(got, typ)
		case "message.new", "message.updated", "message.deleted":
			msg := fr["message"].(map[string]any)
			if msg["id"] != sent.ID {
				t.Fatalf("%s for message %v, want %s", typ, msg["id"], sent.ID)
			}
			got = append(got, typ)
		case "user.updated":
			if u := fr["user"].(map[string]any); u["id"] != string(testkit.ID("ana")) || u["name"] != "Ana Q" {
				t.Fatalf("user.updated carries %v", u)
			}
			got = append(got, typ)
		}
	}
	want := []string{"message.new", "message.updated", "reaction.new", "message.deleted", "user.updated"}
	if !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	if fr, err := mallory.read(500 * time.Millisecond); err == nil {
		t.Fatalf("mallory got a frame: %v", fr)
	}
}

// TestSCN_RT_003 measures a 100 ms latency, so it does not run in parallel: Go runs it before the parallel tests of
// the package start, and the other tests' CPU use does not count against Parley.
func TestSCN_RT_003_TwoNodesWithAndWithoutNotify(t *testing.T) {
	f := testkit.NewFixture(t)
	n1 := startNode(t, f.Env, "all", nil)
	n2 := startNode(t, f.Env, "api", nil)
	n1.server(t, f.Acme).must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})

	// Every parley_wake notification must come from a waker connection, never from a send transaction.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watch, err := pgx.Connect(ctx, f.DBT.AppDSN)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := watch.Exec(ctx, "LISTEN parley_wake"); err != nil {
		watch.Close(context.Background())
		t.Fatal(err)
	}
	senders := make(chan uint32, 1000)
	stopped := make(chan struct{})
	// The connection closes only after the listener goroutine has returned: pgx connections are not safe for
	// concurrent use.
	defer func() {
		cancel()
		<-stopped
		watch.Close(context.Background())
	}()
	go func() {
		defer close(stopped)
		for {
			nt, err := watch.WaitForNotification(ctx)
			if err != nil {
				close(senders)
				return
			}
			senders <- nt.PID
		}
	}()

	ben := connect(t, n2, f.Acme, testkit.ID("ben"))
	ana := n1.user(t, f.Acme, testkit.ID("ana"))
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "via notify"})
	if fr := ben.waitFor("message.new", 2*time.Second); fr["message"].(map[string]any)["text"] != "via notify" {
		t.Fatalf("wrong message: %v", fr)
	}

	n2.block.Store(true)
	for i := range 5 {
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "polled"})
		start := time.Now() // the send has committed
		ben.waitFor("message.new", time.Second)
		if took := time.Since(start); took > 100*time.Millisecond {
			t.Fatalf("send %d with NOTIFY blocked reached node 2 after %s, want 100 ms or less", i, took)
		}
	}

	time.Sleep(50 * time.Millisecond)
	cancel()
	wakers := append(n1.S.Waker.PIDs(), n2.S.Waker.PIDs()...)
	count := 0
	for pid := range senders {
		count++
		if !slices.Contains(wakers, pid) {
			t.Fatalf("a parley_wake notification came from backend %d, which is not a waker connection %v", pid, wakers)
		}
	}
	if count == 0 {
		t.Fatal("no parley_wake notification was seen")
	}
}

func TestSCN_CHAT_010_Typing(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n1 := startNode(t, f.Env, "all", nil)
	n2 := startNode(t, f.Env, "api", nil)
	srv := n1.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})

	ana := connect(t, n1, f.Acme, testkit.ID("ana"))
	ben := connect(t, n2, f.Acme, testkit.ID("ben"))
	mallory := connect(t, n1, f.Other, "mallory")

	ana.send(map[string]string{"type": "typing.start", "cid": "messaging:t1"})
	start := ben.waitFor("typing.start", 3*time.Second)
	if start["cid"] != "messaging:t1" || start["user"].(map[string]any)["id"] != string(testkit.ID("ana")) {
		t.Fatalf("typing.start carries %v", start)
	}
	last := time.Now()
	// A second start within 2 s is not forwarded; it does not extend the 6 s either.
	ana.send(map[string]string{"type": "typing.start", "cid": "messaging:t1"})
	stop := ben.next(8 * time.Second)
	if stop["type"] != "typing.stop" {
		t.Fatalf("after typing.start the next frame is %v, want typing.stop", stop)
	}
	if d := time.Since(last); d < 5500*time.Millisecond || d > 7500*time.Millisecond {
		t.Fatalf("typing.stop came %s after the last start, want about 6 s", d)
	}

	ana.send(map[string]string{"type": "typing.start", "cid": "messaging:t1"})
	ben.waitFor("typing.start", 3*time.Second)
	ana.send(map[string]string{"type": "typing.stop", "cid": "messaging:t1"})
	ben.waitFor("typing.stop", time.Second)

	// A non-member's typing reaches nobody; no frame goes to other apps.
	ben.send(map[string]string{"type": "typing.start", "cid": "messaging:nope"})
	for {
		fr, err := ana.read(500 * time.Millisecond)
		if err != nil {
			break
		}
		if fr["type"] == "typing.start" {
			t.Fatalf("ana got %v", fr)
		}
	}
	for {
		fr, err := mallory.read(300 * time.Millisecond)
		if err != nil {
			break
		}
		if fr["type"] != "user.presence.changed" { // her own presence
			t.Fatalf("mallory got a frame: %v", fr)
		}
	}
}

func TestSCN_CHAT_011_PresenceAndInvisible(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n1 := startNode(t, f.Env, "all", nil)
	n2 := startNode(t, f.Env, "api", nil)
	srv := n1.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ana := connect(t, n1, f.Acme, testkit.ID("ana"))

	ben := connect(t, n2, f.Acme, testkit.ID("ben"))
	benPresence := func() map[string]any {
		t.Helper()
		for {
			fr := ana.waitFor("user.presence.changed", 3*time.Second)
			if fr["user"].(map[string]any)["id"] == "ben" {
				return fr
			}
		}
	}
	fr := benPresence()
	if fr["online"] != true {
		t.Fatalf("presence frame %v, want ben online", fr)
	}
	online := func() any {
		var item struct {
			Members []struct {
				User map[string]any `json:"user"`
			} `json:"members"`
		}
		n1.user(t, f.Acme, testkit.ID("ana")).must(http.StatusOK, "GET", "/v1/channels/messaging/t1", nil).Decode(t, &item)
		for _, m := range item.Members {
			if m.User["id"] == "ben" {
				return m.User["online"]
			}
		}
		return nil
	}
	if v := online(); v != true {
		t.Fatalf("ben in ana's member list: online %v, want true", v)
	}

	ben.conn.Close(1000, "")
	fr = benPresence()
	if fr["online"] != false {
		t.Fatalf("presence frame %v, want ben offline", fr)
	}

	srv.must(http.StatusOK, "PATCH", "/v1/users/ben", map[string]any{"invisible": true})
	ana.waitFor("user.updated", 3*time.Second)
	connect(t, n2, f.Acme, testkit.ID("ben"))
	for {
		fr, err := ana.read(time.Second)
		if err != nil {
			break
		}
		if fr["type"] == "user.presence.changed" && fr["user"].(map[string]any)["id"] == "ben" {
			t.Fatalf("an invisible user made a presence frame: %v", fr)
		}
	}
	if v := online(); v != false {
		t.Fatalf("invisible ben in ana's member list: online %v, want false", v)
	}
}

// TestSCN_RT_006_SlowConsumer is the 4010 part of SCN-RT-006. It runs here, on a direct TCP connection to the node,
// because the Compose port proxy reads the socket for a client that stops reading.
func TestSCN_RT_006_SlowConsumer(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	// Messages of 20,000 characters: 2,000 events are 40 MB, far more than the kernel's socket buffers hold, so the
	// node's send queue must overflow.
	var cfg map[string]any
	srv.must(http.StatusOK, "GET", "/v1/channel-types-defaults", nil).Decode(t, &cfg)
	delete(cfg, "$schema")
	cfg["max_message_length"] = 20000
	srv.must(http.StatusCreated, "POST", "/v1/channel-types", map[string]any{"name": "big", "config": cfg})
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "big", "id": "slow", "members": members("ana", "ben")})

	// A raw WebSocket client: it upgrades, authenticates and then reads nothing.
	u, _ := url.Parse(n.URL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4096)
	}
	fmt.Fprintf(conn, "GET /v1/connect HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: parley.v1\r\n\r\n", u.Host)
	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	tok, _ := auth.SignUserToken(f.Acme.Secret, testkit.ID("ben"), time.Hour, time.Now())
	auth, _ := json.Marshal(map[string]string{"type": "auth", "api_key": f.Acme.APIKey, "token": tok})
	if _, err := conn.Write(maskedFrame(auth)); err != nil {
		t.Fatal(err)
	}

	ana := n.user(t, f.Acme, testkit.ID("ana"))
	text := strings.Repeat("y", 20000)
	var wg sync.WaitGroup
	var sent atomic.Int64
	work := make(chan struct{})
	for range 25 {
		wg.Go(func() {
			for range work {
				if r := ana.do("POST", "/v1/channels/big/slow/messages", map[string]any{"text": text}); r.Status != http.StatusOK {
					t.Errorf("send: %d %s", r.Status, r.Body)
				}
				sent.Add(1)
			}
		})
	}
	start := time.Now()
	go func() {
		for range 2000 {
			work <- struct{}{}
		}
		close(work)
	}()
	// The client reads again after 600 events (12 MB, far past the send buffer), and well within the 30 s write
	// timeout, after which the node drops a client that reads nothing: after the frames that fit the buffers comes
	// the close frame with 4010.
	for sent.Load() < 600 {
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("600 sends in %s", time.Since(start))
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	code, err := readCloseCode(br)
	if err != nil {
		t.Fatal(err)
	}
	if code != 4010 {
		t.Fatalf("close code %d, want 4010", code)
	}
	wg.Wait()
}

func maskedFrame(payload []byte) []byte {
	mask := []byte{1, 2, 3, 4}
	out := []byte{0x81}
	switch {
	case len(payload) < 126:
		out = append(out, 0x80|byte(len(payload)))
	default:
		out = append(out, 0x80|126, byte(len(payload)>>8), byte(len(payload)))
	}
	out = append(out, mask...)
	for i, b := range payload {
		out = append(out, b^mask[i%4])
	}
	return out
}

// readCloseCode reads server frames until a close frame and returns its code.
func readCloseCode(r *bufio.Reader) (int, error) {
	for {
		op, body, err := readServerFrame(r)
		if err != nil {
			return 0, err
		}
		if op == 8 {
			if len(body) < 2 {
				return 1005, nil
			}
			return int(binary.BigEndian.Uint16(body)), nil
		}
	}
}

// readServerFrame reads one unmasked server frame and returns its opcode and payload.
func readServerFrame(r *bufio.Reader) (byte, []byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := int64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, nil, err
		}
		n = int64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, nil, err
		}
		n = int64(binary.BigEndian.Uint64(b[:]))
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, err
	}
	return h[0] & 0x0f, body, nil
}

// A client may send its first frames in the same packet as the upgrade request. The node then holds them in the
// buffer that net/http read ahead, and must hand them to the socket intact and in order.
func TestSCN_RT_001_FramesWithTheUpgrade(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "api", nil)
	u, _ := url.Parse(n.URL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tok, _ := auth.SignUserToken(f.Acme.Secret, testkit.ID("ana"), time.Hour, time.Now())
	authFrame, _ := json.Marshal(map[string]string{"type": "auth", "api_key": f.Acme.APIKey, "token": tok})
	req := fmt.Sprintf("GET /v1/connect HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: parley.v1\r\n\r\n", u.Host)
	one := append([]byte(req), maskedFrame(authFrame)...)
	one = append(one, maskedFrame([]byte(`{"type":"ping"}`))...)
	if _, err := conn.Write(one); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil || !strings.Contains(status, " 101 ") {
		t.Fatalf("upgrade: %q %v", status, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	for _, want := range []string{"connection.ok", "health.check"} {
		op, body, err := readServerFrame(br)
		if err != nil {
			t.Fatalf("waiting for %s: %v", want, err)
		}
		var fr map[string]any
		if op != 1 || json.Unmarshal(body, &fr) != nil || fr["type"] != want {
			t.Fatalf("frame %d %s, want %s", op, body, want)
		}
	}
}
