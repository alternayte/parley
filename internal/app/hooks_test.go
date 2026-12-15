package app_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/app"
	fakehooks "github.com/alternayte/parley/internal/fakes/hooks"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_INT_002_BeforeSendHook(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	hs := fakehooks.New()
	t.Cleanup(hs.Close)
	n := startNode(t, rf.Env, "all", func(s *app.Server) { s.Hooks.Guard.AllowPrivate = true })
	srv := n.server(t, rf.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ana := n.user(t, rf.Acme, testkit.ID("ana"))
	rae := n.user(t, rf.Acme, testkit.ID("rae"))

	var hook struct {
		Secret      string `json:"secret"`
		FailureMode string `json:"failure_mode"`
		State       string `json:"state"`
	}
	srv.must(http.StatusOK, "PUT", "/v1/channel-types/messaging/hook", map[string]any{"url": hs.URL}).Decode(t, &hook)
	testkit.Secret("hook secret", hook.Secret)
	if hook.FailureMode != "allow" || !strings.HasPrefix(hook.Secret, "hksec_") {
		t.Fatalf("messaging hook %+v, want failure mode allow and a secret", hook)
	}
	var strict struct {
		Secret      string `json:"secret"`
		FailureMode string `json:"failure_mode"`
	}
	srv.must(http.StatusOK, "PUT", "/v1/channel-types/review/hook", map[string]any{"url": hs.URL}).Decode(t, &strict)
	testkit.Secret("hook secret", strict.Secret)
	if strict.FailureMode != "reject" {
		t.Fatalf("a policy type's hook has failure mode %s, want reject", strict.FailureMode)
	}
	send := func(c *client, cid, text string, extra map[string]any) response {
		body := map[string]any{"text": text}
		for k, v := range extra {
			body[k] = v
		}
		typ, id, _ := strings.Cut(cid, ":")
		return c.do("POST", "/v1/channels/"+typ+"/"+id+"/messages", body)
	}

	t.Run("allow sends a signed call at full", func(t *testing.T) {
		if r := send(ana, "messaging:t1", "hello hook", nil); r.Status != http.StatusOK {
			t.Fatalf("send: %d %s", r.Status, r.Body)
		}
		body, h := hs.Last()
		if !receiver.Verify(hook.Secret, receiver.Request{Header: h, Body: body}, time.Minute) {
			t.Fatal("the hook call is not signed with the hook secret")
		}
		var req struct {
			Message struct {
				Text string `json:"text"`
			} `json:"message"`
			User struct {
				ID    string `json:"id"`
				Level string `json:"level"`
			} `json:"user"`
			Channel struct {
				CID string `json:"cid"`
			} `json:"channel"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		if req.Message.Text != "hello hook" || req.User.ID != string(testkit.ID("ana")) || req.User.Level != "full" || req.Channel.CID != "messaging:t1" {
			t.Fatalf("hook body %s", body)
		}
	})

	t.Run("reject refuses the send with the reason", func(t *testing.T) {
		hs.Set(fakehooks.Script{Mode: "reject", Reason: "No offers in this channel."})
		r := send(ana, "messaging:t1", "cheap offer", nil)
		checkProblem(t, r, http.StatusUnprocessableEntity, "hook_rejected")
		if !strings.Contains(string(r.Body), "No offers in this channel.") {
			t.Fatalf("the problem does not carry the reason: %s", r.Body)
		}
	})

	t.Run("rewrite changes the text", func(t *testing.T) {
		hs.Set(fakehooks.Script{Mode: "rewrite", Message: map[string]any{"text": "rewritten by the hook"}})
		r := send(ana, "messaging:t1", "original", nil)
		if r.Status != http.StatusOK || r.JSON(t)["text"] != "rewritten by the hook" {
			t.Fatalf("send after rewrite: %d %s", r.Status, r.Body)
		}
	})

	t.Run("a rewrite that adds a blocklisted word is refused", func(t *testing.T) {
		srv.must(http.StatusOK, "PUT", "/v1/blocklists/hookspam", map[string]any{"mode": "word", "words": []string{"spam"}})
		setBlocklist(t, srv, "hookspam", "block")
		hs.Set(fakehooks.Script{Mode: "rewrite", Message: map[string]any{"text": "now with sp4m"}})
		checkProblem(t, send(ana, "messaging:t1", "clean text", nil), http.StatusBadRequest, "blocklist_blocked")
		setBlocklist(t, srv, "hookspam", "mask")
		r := send(ana, "messaging:t1", "clean text", nil)
		if r.Status != http.StatusOK || r.JSON(t)["text"] != "now with ****" {
			t.Fatalf("a masked rewrite: %d %s", r.Status, r.Body)
		}
		cfg := srv.must(http.StatusOK, "GET", "/v1/channel-types/messaging", nil).JSON(t)["config"].(map[string]any)
		cfg["blocklists"] = []map[string]any{}
		srv.must(http.StatusOK, "PUT", "/v1/channel-types/messaging", map[string]any{"config": cfg})
	})

	t.Run("a rewrite that adds an external attachment in a policy channel is refused", func(t *testing.T) {
		hs.Set(fakehooks.Script{Mode: "rewrite", Message: map[string]any{"attachments": []map[string]any{{"url": "https://docs.test/a"}}}})
		checkProblem(t, send(rae, "review:m1", "my review", nil), http.StatusBadRequest, "validation_failed")
	})

	t.Run("a slow hook applies the failure mode after the timeout", func(t *testing.T) {
		hs.Set(fakehooks.Script{Mode: "slow", Delay: 6 * time.Second})
		start := time.Now()
		if r := send(ana, "messaging:t1", "slow but allowed", nil); r.Status != http.StatusOK {
			t.Fatalf("failure mode allow: %d %s", r.Status, r.Body)
		}
		if d := time.Since(start); d > 3*time.Second || d < 1400*time.Millisecond {
			t.Fatalf("the send took %s; the hook timeout is 1.5 s", d)
		}
		start = time.Now()
		checkProblem(t, send(rae, "review:m1", "slow and refused", nil), http.StatusUnprocessableEntity, "hook_rejected")
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("the refused send took %s", d)
		}
	})

	t.Run("20 failures in a minute pause the hook for 5 minutes", func(t *testing.T) {
		hs.Set(fakehooks.Script{Mode: "error"})
		srv.must(http.StatusOK, "PUT", "/v1/channel-types/messaging/hook", map[string]any{"timeout_ms": 1500})
		for i := 0; i < 20; i++ {
			if r := send(ana, "messaging:t1", "during failures", nil); r.Status != http.StatusOK {
				t.Fatalf("send %d with failure mode allow: %d %s", i, r.Status, r.Body)
			}
		}
		var state struct {
			State         string     `json:"state"`
			PausedUntil   *time.Time `json:"paused_until"`
			RecentFailure string     `json:"recent_failure"`
		}
		srv.must(http.StatusOK, "GET", "/v1/channel-types/messaging/hook", nil).Decode(t, &state)
		if state.State != "paused" || state.PausedUntil == nil || time.Until(*state.PausedUntil) < 4*time.Minute || state.RecentFailure == "" {
			t.Fatalf("hook state after 20 failures: %+v", state)
		}
		calls := hs.Calls()
		hs.Set(fakehooks.Script{Mode: "reject", Reason: "would refuse"})
		if r := send(ana, "messaging:t1", "while paused", nil); r.Status != http.StatusOK {
			t.Fatalf("send while paused: %d %s", r.Status, r.Body)
		}
		if hs.Calls() != calls {
			t.Fatal("a paused hook was called")
		}
	})
}
