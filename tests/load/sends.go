package main

import (
	"context"
	"flag"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// delivery tracks the sends of a run and the message.new frames that each recipient gets.
type delivery struct {
	mu       sync.Mutex
	sent     map[string]sent             // message ID → the send
	got      map[string]map[string]recvd // message ID → recipient → first frame
	dups     atomic.Int64
	sendErrs atomic.Int64
	sendTook samples // the time of each send request, so a report tells slow sends from slow delivery
	firstErr atomic.Value
}

type sent struct {
	at      time.Time
	node    int
	sender  string
	members int
}

type recvd struct {
	at   time.Time
	node int
}

func newDelivery() *delivery {
	return &delivery{sent: map[string]sent{}, got: map[string]map[string]recvd{}}
}

func (d *delivery) onFrame(s *sock, f *frame, at time.Time) {
	if f.Type != "message.new" || f.Message == nil || f.Message.User.ID == s.user {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.got[f.Message.ID]
	if m == nil {
		m = map[string]recvd{}
		d.got[f.Message.ID] = m
	}
	if _, ok := m[s.user]; ok {
		d.dups.Add(1)
		return
	}
	m[s.user] = recvd{at: at, node: s.node}
}

// send posts one message as sender on its node and records the send.
func (d *delivery) send(ctx context.Context, e *env, node int, cid, sender string, members int, text string) {
	var out struct {
		ID string `json:"id"`
	}
	start := time.Now()
	_, _, err := e.call(ctx, e.nodes[node], "POST", "/v1/channels/"+cidPath(cid)+"/messages", e.userToken(sender),
		map[string]any{"text": text}, &out)
	if err != nil {
		d.sendErrs.Add(1)
		d.firstErr.CompareAndSwap(nil, err.Error())
		return
	}
	d.sendTook.add(time.Since(start))
	d.mu.Lock()
	d.sent[out.ID] = sent{at: start, node: node, sender: sender, members: members}
	d.mu.Unlock()
}

func cidPath(cid string) string {
	for i := range cid {
		if cid[i] == ':' {
			return cid[:i] + "/" + cid[i+1:]
		}
	}
	return cid
}

// result counts lost and extra deliveries and splits the latencies by same node and other node. byWindow is the p95
// of every delivery, in ms, by 10 s window of send time: it tells a slow start from delays all through the run.
func (d *delivery) result() (same, cross []time.Duration, lost, missingMsgs int, byWindow []float64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var s, c samples
	var first time.Time
	for _, snd := range d.sent {
		if first.IsZero() || snd.at.Before(first) {
			first = snd.at
		}
	}
	var windows []samples
	for id, snd := range d.sent {
		w := int(snd.at.Sub(first) / (10 * time.Second))
		for len(windows) <= w {
			windows = append(windows, samples{})
		}
		got := d.got[id]
		if want := snd.members - 1; len(got) < want {
			lost += want - len(got)
			missingMsgs++
		}
		for _, r := range got {
			windows[w].add(r.at.Sub(snd.at))
			if r.node == snd.node {
				s.add(r.at.Sub(snd.at))
			} else {
				c.add(r.at.Sub(snd.at))
			}
		}
	}
	for i := range windows {
		byWindow = append(byWindow, pct(windows[i].sorted(), 95))
	}
	return s.sorted(), c.sorted(), lost, missingMsgs, byWindow
}

// sends runs SCN-LOAD-003 (NFR-004): standard channels of 6 members (5 recipients), -rate sends per second for
// -duration, users spread over the nodes. Each user sends from its own node.
func sends(ctx context.Context, e *env, args []string) error {
	fs := flag.NewFlagSet("sends", flag.ContinueOnError)
	rate := fs.Int("rate", 2000, "sends per second")
	dur := fs.Duration("duration", time.Minute, "how long to send")
	nch := fs.Int("channels", 600, "the number of channels")
	members := fs.Int("members", 6, "members per channel")
	settle := fs.Duration("settle", 10*time.Second, "the wait between the connects and the first measured send")
	if err := fs.Parse(args); err != nil {
		return err
	}
	users := make([]string, *nch**members)
	for i := range users {
		users[i] = fmt.Sprintf("n%06d", i)
	}
	if err := e.upsertUsers(ctx, users); err != nil {
		return err
	}
	cids := make([]string, *nch)
	idx := make([]int, *nch)
	for i := range cids {
		cids[i], idx[i] = fmt.Sprintf("messaging:l%05d", i), i
	}
	if err := parallel(ctx, idx, 32, func(ctx context.Context, i int) error {
		return e.createChannel(ctx, "messaging", fmt.Sprintf("l%05d", i), users[i**members:(i+1)**members], nil)
	}); err != nil {
		return err
	}
	d := newDelivery()
	socks, err := e.dialAll(ctx, users, d.onFrame)
	if err != nil {
		return err
	}
	defer closeAll(socks)
	// NFR-004 measures steady sends: the presence events of the connects drain first. The failover scenario keeps
	// its reconnect burst, because that burst is what NFR-010 measures.
	time.Sleep(*settle)
	// Round robin over channels, then over the members of a channel, so each user sends at an even, low rate.
	n := pace(ctx, *rate, *dur, 512, func(ctx context.Context, n int) {
		ch := n % *nch
		u := ch**members + (n / *nch)%*members
		d.send(ctx, e, u%len(e.nodes), cids[ch], users[u], *members, fmt.Sprintf("load %d", n))
	})
	time.Sleep(15 * time.Second) // drain
	same, cross, lost, missing, byWindow := d.result()
	fields := map[string]any{"rate": *rate, "duration_s": dur.Seconds(), "nodes": len(e.nodes), "sends": n,
		"send_errors": d.sendErrs.Load(), "p95_by_10s_ms": byWindow, "lost_deliveries": lost, "messages_with_loss": missing, "duplicates": d.dups.Load()}
	if v := d.firstErr.Load(); v != nil {
		fields["first_error"] = v
	}
	for k, v := range summary("send_", d.sendTook.sorted()) {
		fields[k] = v
	}
	for k, v := range summary("same_node_", same) {
		fields[k] = v
	}
	for k, v := range summary("other_node_", cross) {
		fields[k] = v
	}
	pass := d.sendErrs.Load() == 0 && lost == 0 && d.dups.Load() == 0 && len(same) > 0 && pct(same, 95) <= 150 &&
		(len(e.nodes) < 2 || (len(cross) > 0 && pct(cross, 95) <= 250))
	e.report("SCN-LOAD-003", pass, fields)
	return nil
}

func closeAll(socks []*sock) {
	for _, s := range socks {
		if s != nil {
			_ = s.conn.CloseNow()
		}
	}
}
