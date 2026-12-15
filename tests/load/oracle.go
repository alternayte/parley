package main

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"time"
)

// oracle runs SCN-LOAD-008 (SI-20): for each input that takes a user reference, -n interleaved calls with the ID of
// a member that the caller sees below full and with the ID of a non-member. The answers must have the same status,
// and the two latency distributions must not differ (two-sample Kolmogorov–Smirnov, p ≥ 0.01). The inputs are those
// of TestSCN_DSC_017_OraclePass in internal/app/leak_test.go; keep the two lists equal. The upload with user_id is
// left out: its time is the time to store the file, and the leak suite checks its status.
func oracle(ctx context.Context, e *env, args []string) error {
	fs := flag.NewFlagSet("oracle", flag.ContinueOnError)
	n := fs.Int("n", 200, "calls per ID and input")
	if err := fs.Parse(args); err != nil {
		return err
	}
	const author, viewer, reviewer2, editor, outsider = "o-author", "o-viewer", "o-rev2", "o-editor", "o-outsider"
	if err := e.upsertUsers(ctx, []string{author, viewer, reviewer2, editor, outsider}); err != nil {
		return err
	}
	var tpl struct {
		ID         string `json:"id"`
		Definition struct {
			Parties []struct {
				Name string `json:"name"`
			} `json:"parties"`
		} `json:"definition"`
	}
	if _, _, err := e.call(ctx, e.nodes[0], "POST", "/v1/policy-templates", e.serverToken(),
		map[string]any{"name": "oracle-double", "preset": "peer_review_double_blind"}, &tpl); err != nil {
		return err
	}
	if _, _, err := e.call(ctx, e.nodes[0], "POST", "/v1/channel-types", e.serverToken(),
		map[string]any{"name": "oracle", "policy_template_id": tpl.ID}, nil); err != nil {
		return err
	}
	parties := map[string]string{author: "author", viewer: "reviewer", reviewer2: "reviewer", editor: "editor"}
	members := []string{author, viewer, reviewer2, editor}
	if err := e.createChannel(ctx, "oracle", "o1", members, func(i int) string { return parties[members[i]] }); err != nil {
		return err
	}
	// The viewer holds ban_user as a channel moderator, so the ban inputs reach the member lookup.
	if _, _, err := e.call(ctx, e.nodes[0], "PATCH", "/v1/channels/oracle/o1/members/"+viewer, e.serverToken(),
		map[string]any{"channel_role": "moderator"}, nil); err != nil {
		return err
	}
	tok := e.userToken(viewer)
	var first struct {
		ID string `json:"id"`
	}
	if _, _, err := e.call(ctx, e.nodes[0], "POST", "/v1/channels/oracle/o1/messages", tok, map[string]any{"text": "anchor"}, &first); err != nil {
		return err
	}
	cid, path := "oracle:o1", "/v1/channels/oracle/o1"
	type call struct {
		method, path string
		body         any
	}
	inputs := []struct {
		name string
		mk   func(id string) call
	}{
		{"list channels by member", func(id string) call { return call{"GET", "/v1/channels?member=" + id, nil} }},
		{"search by user", func(id string) call { return call{"GET", "/v1/search?query=anchor&user_id=" + id, nil} }},
		{"search in channel by user", func(id string) call {
			return call{"GET", "/v1/search?query=anchor&cid=" + url.QueryEscape(cid) + "&user_id=" + id, nil}
		}},
		{"mention", func(id string) call {
			return call{"POST", path + "/messages", map[string]any{"text": "ping", "mentions": []string{id}}}
		}},
		{"add member", func(id string) call {
			return call{"POST", path + "/members", map[string]any{"members": []map[string]any{{"user_id": id}}}}
		}},
		{"remove member", func(id string) call { return call{"DELETE", path + "/members/" + id, nil} }},
		{"member role", func(id string) call {
			return call{"PATCH", path + "/members/" + id, map[string]any{"channel_role": "member"}}
		}},
		{"member party", func(id string) call {
			return call{"PUT", path + "/members/" + id + "/party", map[string]any{"party": tpl.Definition.Parties[0].Name}}
		}},
		{"reaction as user", func(id string) call {
			return call{"POST", "/v1/messages/" + first.ID + "/reactions", map[string]any{"type": "x", "user_id": id}}
		}},
		{"remove reaction of user", func(id string) call {
			return call{"DELETE", "/v1/messages/" + first.ID + "/reactions?type=x&user_id=" + id, nil}
		}},
		{"mute", func(id string) call { return call{"POST", "/v1/mutes", map[string]any{"user_id": id}} }},
		{"unmute", func(id string) call { return call{"DELETE", "/v1/mutes?user_id=" + id, nil} }},
		{"block", func(id string) call { return call{"POST", "/v1/blocks", map[string]any{"user_id": id}} }},
		{"unblock", func(id string) call { return call{"DELETE", "/v1/blocks?user_id=" + id, nil} }},
		{"view as", func(id string) call { return call{"GET", path + "?as_user=" + id, nil} }},
		{"create channel with member", func(id string) call {
			return call{"POST", "/v1/channels", map[string]any{"type": "oracle", "id": fmt.Sprintf("x%d", time.Now().UnixNano()),
				"members": []map[string]any{{"user_id": id}}}}
		}},
		{"report", func(id string) call {
			return call{"POST", "/v1/reports", map[string]any{"user_id": id, "cid": cid, "reason": "oracle"}}
		}},
		{"ban", func(id string) call { return call{"POST", "/v1/bans", map[string]any{"user_id": id, "cid": cid}} }},
		{"unban", func(id string) call {
			return call{"DELETE", "/v1/bans?user_id=" + id + "&cid=" + url.QueryEscape(cid), nil}
		}},
	}
	allPass := true
	for _, in := range inputs {
		var real, other []time.Duration
		mismatch := 0
		example := ""
		// Warm the path once for each ID, then interleave, starting with the other ID on odd rounds.
		for _, id := range []string{author, outsider} {
			c := in.mk(id)
			_, _, _ = e.call(ctx, e.nodes[0], c.method, c.path, tok, c.body, nil)
		}
		for i := range *n {
			order := []string{author, outsider}
			if i%2 == 1 {
				order = []string{outsider, author}
			}
			status := map[string]int{}
			for _, id := range order {
				c := in.mk(id)
				st, took, _ := e.call(ctx, e.nodes[0], c.method, c.path, tok, c.body, nil)
				status[id] = st
				if id == author {
					real = append(real, took)
				} else {
					other = append(other, took)
				}
			}
			if status[author] != status[outsider] {
				mismatch++
				if example == "" {
					example = fmt.Sprintf("round %d: member %d, non-member %d", i, status[author], status[outsider])
				}
			}
		}
		d, p := ksTest(real, other)
		pass := mismatch == 0 && p >= 0.01
		allPass = allPass && pass
		sr, so := sortedCopy(real), sortedCopy(other)
		e.report("SCN-LOAD-008-input", pass, map[string]any{"input": in.name, "n": *n, "ks_d": d, "ks_p": p,
			"status_mismatch": mismatch, "mismatch_example": example, "member_p50_ms": pct(sr, 50), "nonmember_p50_ms": pct(so, 50),
			"member_p95_ms": pct(sr, 95), "nonmember_p95_ms": pct(so, 95)})
	}
	e.report("SCN-LOAD-008", allPass, map[string]any{"inputs": len(inputs), "n": *n})
	return nil
}

func sortedCopy(d []time.Duration) []time.Duration {
	var s samples
	for _, x := range d {
		s.add(x)
	}
	return s.sorted()
}
