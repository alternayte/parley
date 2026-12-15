package main

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"sync/atomic"
	"time"
)

// words is the vocabulary of the seeded messages, so that a search for one word finds messages in every channel.
var words = []string{"alpha", "bravo", "cargo", "delta", "echo", "fable", "garden", "harbor", "island", "jungle",
	"kettle", "lemon", "meadow", "nectar", "orbit", "pepper", "quartz", "river", "saddle", "timber", "umbra", "valley",
	"walnut", "xenon", "yonder", "zephyr", "anchor", "basket", "candle", "dinner", "ember", "falcon", "glacier", "hammer"}

// dataset runs SCN-LOAD-005 (NFR-006, NFR-007, NFR-008, NFR-012). It seeds an app with -channels channels of two
// members and about a million messages: each probe user is in 50 channels with unread messages, one of them deep.
// Then it measures the channel list, the history page and search as probe users, and the resolver cost: the history
// page of a policy channel with 10 members against a standard channel with the same members.
func dataset(ctx context.Context, e *env, args []string) error {
	fs := flag.NewFlagSet("dataset", flag.ContinueOnError)
	nch := fs.Int("channels", 50000, "the number of channels")
	perProbe := fs.Int("per-probe", 50, "channels of each probe user")
	shallow := fs.Int("shallow", 17, "messages in a channel")
	deep := fs.Int("deep", 200, "messages in the deep channel of each probe user")
	samplesN := fs.Int("samples", 2000, "requests per measurement")
	if err := fs.Parse(args); err != nil {
		return err
	}
	probes := *nch / *perProbe
	writers := 1000
	users := make([]string, 0, probes+writers+10)
	for i := range probes {
		users = append(users, fmt.Sprintf("p%05d", i))
	}
	for i := range writers {
		users = append(users, fmt.Sprintf("w%05d", i))
	}
	panel := make([]string, 10)
	for i := range panel {
		panel[i] = fmt.Sprintf("v%02d", i)
	}
	users = append(users, panel...)
	start := time.Now()
	if err := e.upsertUsers(ctx, users); err != nil {
		return err
	}
	idx := make([]int, *nch)
	for i := range idx {
		idx[i] = i
	}
	probe := func(ch int) string { return fmt.Sprintf("p%05d", ch / *perProbe) }
	writer := func(ch int) string { return fmt.Sprintf("w%05d", ch%writers) }
	if err := parallel(ctx, idx, 64, func(ctx context.Context, i int) error {
		return e.createChannel(ctx, "messaging", fmt.Sprintf("d%05d", i), []string{probe(i), writer(i)}, nil)
	}); err != nil {
		return err
	}
	// One job per message, so the work spreads evenly over the workers.
	type msg struct{ ch, n int }
	var jobs []msg
	for i := range *nch {
		count := *shallow
		if i%*perProbe == 0 {
			count = *deep
		}
		for n := range count {
			jobs = append(jobs, msg{i, n})
		}
	}
	rand.Shuffle(len(jobs), func(a, b int) { jobs[a], jobs[b] = jobs[b], jobs[a] })
	var seeded atomic.Int64
	if err := parallel(ctx, jobs, 256, func(ctx context.Context, m msg) error {
		text := fmt.Sprintf("%s %s note %d", words[(m.ch+m.n)%len(words)], words[(m.ch*7+m.n*3)%len(words)], m.n)
		_, _, err := e.call(ctx, e.nodes[m.ch%len(e.nodes)], "POST", fmt.Sprintf("/v1/channels/messaging/d%05d/messages", m.ch),
			e.serverToken(), map[string]any{"text": text, "user_id": writer(m.ch)}, nil)
		if err == nil {
			seeded.Add(1)
		}
		return err
	}); err != nil {
		return err
	}
	seedTime := time.Since(start)

	// The policy channel and its standard twin, with the same 10 members and 100 messages each.
	var tpl struct {
		ID string `json:"id"`
	}
	if _, _, err := e.call(ctx, e.nodes[0], "POST", "/v1/policy-templates", e.serverToken(),
		map[string]any{"name": "load-double", "preset": "peer_review_double_blind"}, &tpl); err != nil {
		return err
	}
	if _, _, err := e.call(ctx, e.nodes[0], "POST", "/v1/channel-types", e.serverToken(),
		map[string]any{"name": "loadpol", "policy_template_id": tpl.ID}, nil); err != nil {
		return err
	}
	party := func(i int) string {
		switch {
		case i == 0:
			return "author"
		case i <= 5:
			return "reviewer"
		default:
			return "editor"
		}
	}
	if err := e.createChannel(ctx, "loadpol", "panel", panel, party); err != nil {
		return err
	}
	if err := e.createChannel(ctx, "messaging", "panel", panel, nil); err != nil {
		return err
	}
	for n := range 100 {
		for _, cid := range []string{"loadpol/panel", "messaging/panel"} {
			if _, _, err := e.call(ctx, e.nodes[0], "POST", "/v1/channels/"+cid+"/messages", e.userToken(panel[n%10]),
				map[string]any{"text": fmt.Sprintf("panel note %d", n)}, nil); err != nil {
				return err
			}
		}
	}

	measure := func(fn func(i int) (string, string)) ([]time.Duration, error) {
		var s samples
		items := make([]int, *samplesN)
		for i := range items {
			items[i] = i
		}
		err := parallel(ctx, items, 8, func(ctx context.Context, i int) error {
			path, user := fn(i)
			_, took, err := e.call(ctx, e.nodes[0], "GET", path, e.userToken(user), nil, nil)
			s.add(took)
			return err
		})
		return s.sorted(), err
	}
	list, err := measure(func(i int) (string, string) { return "/v1/channels?limit=50", fmt.Sprintf("p%05d", i%probes) })
	if err != nil {
		return err
	}
	history, err := measure(func(i int) (string, string) {
		p := i % probes
		return fmt.Sprintf("/v1/channels/messaging/d%05d/messages?limit=50", p**perProbe), fmt.Sprintf("p%05d", p)
	})
	if err != nil {
		return err
	}
	search, err := measure(func(i int) (string, string) {
		return "/v1/search?query=" + words[i%len(words)], fmt.Sprintf("p%05d", i%probes)
	})
	if err != nil {
		return err
	}
	// A reviewer sees the author and the other reviewers as aliases in the policy channel.
	pol, err := measure(func(int) (string, string) { return "/v1/channels/loadpol/panel/messages?limit=50", panel[1] })
	if err != nil {
		return err
	}
	std, err := measure(func(int) (string, string) { return "/v1/channels/messaging/panel/messages?limit=50", panel[1] })
	if err != nil {
		return err
	}
	base := map[string]any{"channels": *nch, "messages": seeded.Load(), "seed_s": seedTime.Seconds()}
	with := func(prefix string, d []time.Duration, extra map[string]any) map[string]any {
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range summary(prefix, d) {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	e.report("SCN-LOAD-005-list", pct(list, 95) <= 100, with("", list, map[string]any{"nfr": "NFR-007"}))
	e.report("SCN-LOAD-005-history", pct(history, 95) <= 50, with("", history, map[string]any{"nfr": "NFR-008"}))
	e.report("SCN-LOAD-005-search", pct(search, 95) <= 300, with("", search, map[string]any{"nfr": "NFR-012"}))
	perMsg := (pct(pol, 95) - pct(std, 95)) / 50
	e.report("SCN-LOAD-005-resolver", perMsg <= 2, with("policy_", pol, map[string]any{"nfr": "NFR-006",
		"standard_p95_ms": pct(std, 95), "resolver_ms_per_message_p95": perMsg}))
	return nil
}
