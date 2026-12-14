package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/testkit"
)

// bridgeConfig adds an HTTP bridge destination with a JSONata transform to the receiver, routes bridge.** to it,
// and shortens the outbox retention so the test sees sent rows go.
func bridgeConfig(port int) func(string) string {
	return func(y string) string {
		dest := fmt.Sprintf(`
  bridge-http:
    type: http
    baseUrl: %s
    path: /bridge
    timeoutMs: 10000
    transform:
      expression: '{ "id": $messageId, "type": $substringAfter($topic, "bridge."), "data": $ }'
      onError: Dead

routes:
  - topicPattern: "bridge.**"
    destination: bridge-http
`, testkit.HostURL(port))
		y = strings.Replace(y, "\nroutes:\n", dest, 1)
		return strings.Replace(y, "    policy: AGE\n    maxAge: 7d\n    cleanupInterval: 1h", "    policy: AGE\n    maxAge: 10s\n    cleanupInterval: 5s", 1)
	}
}

func TestSCN_INT_003_Bridges(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	rcv, port, err := receiver.NewOnAll()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rcv.Close)
	testkit.Secret("deliver token", testDeliverToken)
	n := startNode(t, f.Env, "all", nil)
	_, dport := testkit.ListenAll(t, n.S.Deliverer)
	testkit.StartQueueBox(t, f.DBT, testkit.HostURL(dport), testDeliverToken, bridgeConfig(port))
	admin := dashboardClient(t, n, "ops@example.com", true)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	conn := dbtest.Conn(t, f.DBT.AdminDSN)
	bridgeRows := func() int {
		var c int
		if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM queuebox.outbox WHERE topic LIKE 'bridge.%'`).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}

	t.Run("with an empty list no bridge rows exist", func(t *testing.T) {
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "before bridges"})
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/read", map[string]any{})
		time.Sleep(2 * time.Second)
		if c := bridgeRows(); c != 0 {
			t.Fatalf("%d bridge rows with bridges.events empty", c)
		}
	})

	t.Run("each message event arrives reshaped with the channel key", func(t *testing.T) {
		admin.must(http.StatusOK, "PATCH", "/v1/admin/settings", map[string]any{"bridges": map[string]any{"events": []string{"message.*"}}})
		r := ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "bridged hello"})
		id := r.JSON(t)["id"].(string)
		ana.must(http.StatusOK, "PATCH", "/v1/messages/"+id, map[string]any{"text": "bridged edit"})
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/read", map[string]any{})
		got, ok := rcv.Wait("/bridge", 30*time.Second, func(r []receiver.Request) bool { return len(r) >= 3 })
		if !ok {
			t.Fatalf("bridge calls: %d, want message.new, message.updated and message.read", len(got))
		}
		types := map[string]bool{}
		for _, q := range got {
			var b struct {
				ID   string `json:"id"`
				Type string `json:"type"`
				Data struct {
					Type    string `json:"type"`
					AppID   string `json:"app_id"`
					EventID int64  `json:"event_id"`
					Message struct {
						Text string `json:"text"`
						User struct {
							ID string `json:"id"`
						} `json:"user"`
					} `json:"message"`
				} `json:"data"`
			}
			if err := json.Unmarshal(q.Body, &b); err != nil {
				t.Fatalf("bridge body: %v: %s", err, q.Body)
			}
			if b.ID == "" || b.Type != b.Data.Type || !strings.HasPrefix(b.Type, "message.") {
				t.Fatalf("the transform did not reshape the event: %s", q.Body)
			}
			if key := q.Header.Get("X-Message-Key"); key != "bridge:"+f.Acme.ID().String()+":messaging:t1" {
				t.Fatalf("bridge key %q", key)
			}
			if b.Data.AppID != f.Acme.ID().String() || b.Data.EventID == 0 {
				t.Fatalf("bridge data %s", q.Body)
			}
			// The dispatcher renders the row when it writes it: a fast edit can already show in message.new.
			text := b.Data.Message.Text
			if b.Data.Type == "message.new" && ((text != "bridged hello" && text != "bridged edit") || b.Data.Message.User.ID != string(testkit.ID("ana"))) {
				t.Fatalf("a bridge carries the event at full: %s", q.Body)
			}
			types[b.Type] = true
		}
		for _, want := range []string{"message.new", "message.updated", "message.read"} {
			if !types[want] {
				t.Fatalf("no bridged %s in %v", want, types)
			}
		}
	})

	t.Run("sent bridge rows are gone after the retention window", func(t *testing.T) {
		waitUntil(t, 60*time.Second, func() bool { return bridgeRows() == 0 }, "sent bridge rows stay after the retention window")
	})
}
