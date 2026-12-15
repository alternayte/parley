package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sync/atomic"
	"time"
)

// sockets opens -n sockets of -n users on the first node and holds them with heartbeats for -hold (SCN-LOAD-002).
// The node's RSS and CPU are measured by scripts/load.sh on the node host while the line "holding" is on stderr.
func sockets(ctx context.Context, e *env, args []string) error {
	fs := flag.NewFlagSet("sockets", flag.ContinueOnError)
	n := fs.Int("n", 50000, "the number of sockets")
	hold := fs.Duration("hold", 2*time.Minute, "how long to hold them")
	if err := fs.Parse(args); err != nil {
		return err
	}
	users := make([]string, *n)
	for i := range users {
		users[i] = fmt.Sprintf("s%06d", i)
	}
	if err := e.upsertUsers(ctx, users); err != nil {
		return err
	}
	e.nodes = e.nodes[:1]
	start := time.Now()
	var failed atomic.Int64
	var firstErr atomic.Value
	var open []*sock
	// A failed handshake is counted, not fatal: the report shows how many of n held.
	out := make([]*sock, len(users))
	idx := make([]int, len(users))
	for i := range idx {
		idx[i] = i
	}
	_ = parallel(ctx, idx, 256, func(ctx context.Context, i int) error {
		s, err := e.dial(ctx, users[i], 0, nil)
		if err != nil {
			failed.Add(1)
			firstErr.CompareAndSwap(nil, err.Error())
			return nil
		}
		out[i] = s
		return nil
	})
	for _, s := range out {
		if s != nil {
			open = append(open, s)
		}
	}
	opened := time.Since(start)
	fmt.Fprintf(os.Stderr, "holding %d sockets\n", len(open))
	time.Sleep(*hold)
	alive := 0
	for _, s := range open {
		select {
		case <-s.closed:
		default:
			alive++
		}
	}
	fields := map[string]any{"sockets": *n, "opened": len(open), "failed": failed.Load(),
		"alive_after_hold": alive, "hold_s": hold.Seconds(), "open_s": opened.Seconds()}
	if v := firstErr.Load(); v != nil {
		fields["first_error"] = v
	}
	e.report("SCN-LOAD-002-sockets", alive == *n, fields)
	for _, s := range open {
		_ = s.conn.CloseNow()
	}
	return nil
}
