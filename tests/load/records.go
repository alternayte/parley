package main

import (
	"context"
	"flag"
	"fmt"
	"sync/atomic"
	"time"
)

// records runs SCN-LOAD-004 (NFR-005): -rate record sends per second over -channels record channels for -duration,
// then the chain of every channel verifies.
func records(ctx context.Context, e *env, args []string) error {
	fs := flag.NewFlagSet("records", flag.ContinueOnError)
	rate := fs.Int("rate", 1000, "sends per second")
	dur := fs.Duration("duration", time.Minute, "how long to send")
	nch := fs.Int("channels", 500, "the number of record channels")
	members := fs.Int("members", 4, "members per channel")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if status, _, err := e.call(ctx, e.nodes[0], "POST", "/v1/channel-types", e.serverToken(),
		map[string]any{"name": "loadrec", "record": true}, nil); err != nil && status != 409 {
		return err
	}
	users := make([]string, *nch**members)
	for i := range users {
		users[i] = fmt.Sprintf("r%06d", i)
	}
	if err := e.upsertUsers(ctx, users); err != nil {
		return err
	}
	idx := make([]int, *nch)
	for i := range idx {
		idx[i] = i
	}
	if err := parallel(ctx, idx, 32, func(ctx context.Context, i int) error {
		return e.createChannel(ctx, "loadrec", fmt.Sprintf("c%05d", i), users[i**members:(i+1)**members], nil)
	}); err != nil {
		return err
	}
	var lat samples
	var errs atomic.Int64
	var firstErr atomic.Value
	n := pace(ctx, *rate, *dur, 512, func(ctx context.Context, n int) {
		ch := n % *nch
		u := ch**members + (n / *nch)%*members
		_, took, err := e.call(ctx, e.nodes[u%len(e.nodes)], "POST", fmt.Sprintf("/v1/channels/loadrec/c%05d/messages", ch),
			e.userToken(users[u]), map[string]any{"text": fmt.Sprintf("record %d", n)}, nil)
		if err != nil {
			errs.Add(1)
			firstErr.CompareAndSwap(nil, err.Error())
			return
		}
		lat.add(took)
	})
	var invalid, rows atomic.Int64
	verr := parallel(ctx, idx, 16, func(ctx context.Context, i int) error {
		var rep struct {
			Rows  int64 `json:"rows"`
			Valid bool  `json:"valid"`
		}
		if _, _, err := e.call(ctx, e.nodes[0], "GET", fmt.Sprintf("/v1/channels/loadrec/c%05d/record/verify", i), e.serverToken(), nil, &rep); err != nil {
			return err
		}
		rows.Add(rep.Rows)
		if !rep.Valid {
			invalid.Add(1)
		}
		return nil
	})
	sorted := lat.sorted()
	fields := map[string]any{"rate": *rate, "duration_s": dur.Seconds(), "channels": *nch, "sends": n, "send_errors": errs.Load(),
		"chains_invalid": invalid.Load(), "record_rows": rows.Load()}
	for k, v := range summary("send_", sorted) {
		fields[k] = v
	}
	if v := firstErr.Load(); v != nil {
		fields["first_error"] = v
	}
	if verr != nil {
		fields["verify_error"] = verr.Error()
	}
	e.report("SCN-LOAD-004", errs.Load() == 0 && verr == nil && invalid.Load() == 0 && len(sorted) > 0 && pct(sorted, 95) <= 150, fields)
	return nil
}
