package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// failover runs SCN-LOAD-007 (NFR-010): sends over 3 nodes; after -kill-after the line "kill now" on stderr asks
// scripts/load.sh to kill the last node. Its clients reconnect to the next node and sync from their cursor. Every
// affected client must be back within 10 s, and every member must have every message.
func failover(ctx context.Context, e *env, args []string) error {
	fs := flag.NewFlagSet("failover", flag.ContinueOnError)
	rate := fs.Int("rate", 2000, "sends per second")
	dur := fs.Duration("duration", time.Minute, "how long to send")
	killAfter := fs.Duration("kill-after", 20*time.Second, "when to kill the last node")
	nch := fs.Int("channels", 600, "the number of channels")
	members := fs.Int("members", 6, "members per channel")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(e.nodes) < 2 {
		return fmt.Errorf("failover needs at least 2 nodes")
	}
	users := make([]string, *nch**members)
	for i := range users {
		users[i] = fmt.Sprintf("f%06d", i)
	}
	if err := e.upsertUsers(ctx, users); err != nil {
		return err
	}
	idx := make([]int, *nch)
	for i := range idx {
		idx[i] = i
	}
	if err := parallel(ctx, idx, 32, func(ctx context.Context, i int) error {
		return e.createChannel(ctx, "messaging", fmt.Sprintf("k%05d", i), users[i**members:(i+1)**members], nil)
	}); err != nil {
		return err
	}
	d := newDelivery()
	// Frames that come twice, live and again in the sync, are expected here; only the first counts.
	onFrame := func(s *sock, f *frame, at time.Time) {
		if f.Type != "message.new" || f.Message == nil || f.Message.User.ID == s.user {
			return
		}
		d.mu.Lock()
		m := d.got[f.Message.ID]
		if m == nil {
			m = map[string]recvd{}
			d.got[f.Message.ID] = m
		}
		if _, ok := m[s.user]; !ok {
			m[s.user] = recvd{at: at, node: s.node}
		}
		d.mu.Unlock()
	}
	socks, err := e.dialAll(ctx, users, onFrame)
	if err != nil {
		return err
	}
	dead := len(e.nodes) - 1
	var down sync.Map // node → true after its sockets closed
	var mu sync.Mutex
	var resync []time.Duration
	// The parts of a resync: the first failed dial attempts, the dial that worked, and the sync request.
	var dialWait, dialTook, syncTook samples
	var attempts atomic.Int64
	var failures []string
	var wg sync.WaitGroup
	// A socket of the killed node that has not closed by the end of the sends will not: the kill failed. Its wait
	// ends then, so the run reports the failure instead of waiting forever.
	waitCtx, stopWaiting := context.WithCancel(ctx)
	defer stopWaiting()
	for i, s := range socks {
		if s.node != dead {
			continue
		}
		wg.Add(1)
		go func(i int, old *sock) {
			defer wg.Done()
			select {
			case <-old.closed:
			case <-waitCtx.Done():
				return
			}
			lostAt := time.Now()
			down.Store(dead, true)
			cid := fmt.Sprintf("messaging:k%05d", i / *members)
			next := (old.node + 1) % len(e.nodes)
			for time.Since(lostAt) < 30*time.Second {
				attempts.Add(1)
				dialAt := time.Now()
				s, err := e.dial(ctx, old.user, next, onFrame)
				if err != nil {
					time.Sleep(200 * time.Millisecond)
					continue
				}
				socks[i] = s
				dialWait.add(dialAt.Sub(lostAt))
				dialTook.add(time.Since(dialAt))
				syncAt := time.Now()
				var res struct {
					Events []json.RawMessage `json:"events"`
				}
				if _, _, err := e.call(ctx, e.nodes[next], "POST", "/v1/sync", e.userToken(old.user),
					map[string]any{"channel_cids": []string{cid}, "cursor": old.cursor}, &res); err != nil {
					mu.Lock()
					failures = append(failures, err.Error())
					mu.Unlock()
					return
				}
				now := time.Now()
				syncTook.add(now.Sub(syncAt))
				for _, raw := range res.Events {
					var f frame
					if json.Unmarshal(raw, &f) == nil {
						onFrame(s, &f, now)
					}
				}
				mu.Lock()
				resync = append(resync, now.Sub(lostAt))
				mu.Unlock()
				return
			}
			mu.Lock()
			failures = append(failures, old.user+" did not reconnect within 30 s")
			mu.Unlock()
		}(i, s)
	}
	go func() {
		time.Sleep(*killAfter)
		fmt.Fprintln(os.Stderr, "kill now")
	}()
	n := pace(ctx, *rate, *dur, 512, func(ctx context.Context, n int) {
		ch := n % *nch
		u := ch**members + (n / *nch)%*members
		node := u % len(e.nodes)
		// A client whose node is gone sends to the next node, as the SDK does.
		if _, gone := down.Load(node); gone {
			node = (node + 1) % len(e.nodes)
		}
		d.send(ctx, e, node, fmt.Sprintf("messaging:k%05d", ch), users[u], *members, fmt.Sprintf("failover %d", n))
	})
	time.Sleep(15 * time.Second)
	stopWaiting()
	wg.Wait()
	closeAll(socks)
	_, _, lost, missing, _ := d.result()
	var worst time.Duration
	for _, r := range resync {
		worst = max(worst, r)
	}
	affected := len(users) / len(e.nodes)
	fields := map[string]any{"rate": *rate, "nodes": len(e.nodes), "sends": n, "send_errors": d.sendErrs.Load(),
		"affected_clients": affected, "resynced": len(resync), "resync_max_s": worst.Seconds(), "lost_deliveries": lost,
		"messages_with_loss": missing}
	_, killed := down.Load(dead)
	fields["node_killed"] = killed
	fields["dial_attempts"] = attempts.Load()
	for k, v := range summary("dial_wait_", dialWait.sorted()) {
		fields[k] = v
	}
	for k, v := range summary("dial_", dialTook.sorted()) {
		fields[k] = v
	}
	for k, v := range summary("sync_", syncTook.sorted()) {
		fields[k] = v
	}
	if len(failures) > 0 {
		fields["failures"] = len(failures)
		fields["first_failure"] = failures[0]
	}
	if v := d.firstErr.Load(); v != nil {
		fields["first_send_error"] = v
	}
	e.report("SCN-LOAD-007", len(resync) == affected && len(failures) == 0 && worst <= 10*time.Second && lost == 0, fields)
	return nil
}
