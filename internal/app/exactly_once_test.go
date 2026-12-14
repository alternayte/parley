package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_NTF_008_ExactlyOnce(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	ctx := context.Background()
	testkit.Secret("deliver token", testDeliverToken)
	// The api node takes the sends and the deliver calls; worker nodes run the dispatcher and restart.
	api := startNode(t, f.Env, "api", func(s *app.Server) {
		s.Deliverer.Token = testDeliverToken
		s.Deliverer.Guard.AllowPrivate = true // the receiver listens on loopback
	})
	_, port := testkit.ListenAll(t, api.S.Deliverer)
	testkit.StartQueueBox(t, f.DBT, testkit.HostURL(port), testDeliverToken, nil)
	srv := api.server(t, f.Acme)
	rcv := receiver.New()
	defer rcv.Close()
	createHook(t, srv, rcv.URL()+"/once", map[string]any{"events": []string{"message.new"}})
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "fail", "members": members("ana", "ben")})
	ana := api.user(t, f.Acme, testkit.ID("ana"))
	admin := dbtest.Conn(t, f.DBT.AdminDSN)

	t.Run("a send that fails after its event_log insert leaves no event and no delivery", func(t *testing.T) {
		for _, q := range []string{
			`CREATE FUNCTION parley.fail_after_event() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'forced rollback'; END $$`,
			`CREATE TRIGGER fail_after_event AFTER INSERT ON parley.event_log FOR EACH ROW WHEN (NEW.cid = 'messaging:fail') EXECUTE FUNCTION parley.fail_after_event()`,
		} {
			if _, err := admin.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		defer func() {
			_, _ = admin.Exec(ctx, `DROP TRIGGER fail_after_event ON parley.event_log; DROP FUNCTION parley.fail_after_event()`)
		}()
		if r := ana.do("POST", "/v1/channels/messaging/fail/messages", map[string]any{"text": "lost"}); r.Status != http.StatusInternalServerError {
			t.Fatalf("the failing send answers %d %s", r.Status, r.Body)
		}
		var events, msgs, rows int
		if err := admin.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM parley.event_log WHERE cid = 'messaging:fail' AND kind = 'message.new'),
			(SELECT count(*) FROM parley.messages WHERE cid = 'messaging:fail'),
			(SELECT count(*) FROM queuebox.outbox WHERE payload::text LIKE '%messaging:fail%')`).Scan(&events, &msgs, &rows); err != nil {
			t.Fatal(err)
		}
		if events != 0 || msgs != 0 || rows != 0 {
			t.Fatalf("after the rollback: %d events, %d messages, %d outbox rows", events, msgs, rows)
		}
	})

	t.Run("100 sends across two restarts and a dispatcher killed mid-batch deliver once each", func(t *testing.T) {
		send := func(from, to int) {
			for i := from; i < to; i++ {
				ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": fmt.Sprintf("m%03d", i)})
			}
		}
		lag := func() int {
			var n int
			if err := admin.QueryRow(ctx, `SELECT unread_count FROM parley.channel_members WHERE cid = 'messaging:t1' AND user_id = $1`,
				string(testkit.ID("ben"))).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		w1 := startNode(t, f.Env, "worker", nil)
		send(0, 30)
		waitUntil(t, 20*time.Second, func() bool { return lag() == 30 }, "the first worker counts 30")
		// Hold ben's membership row: the dispatcher blocks inside its batch on the unread counter. Stopping the
		// worker then ends it mid-batch, and its transaction rolls back.
		tx, err := dbtest.Conn(t, f.DBT.AdminDSN).BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM parley.channel_members WHERE cid = 'messaging:t1' AND user_id = $1 FOR UPDATE`,
			string(testkit.ID("ben"))); err != nil {
			t.Fatal(err)
		}
		send(30, 50)
		waitUntil(t, 10*time.Second, func() bool {
			var waiting int
			_ = admin.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%unread_count%'`).Scan(&waiting)
			return waiting > 0
		}, "the dispatcher waits on the held row inside its batch")
		w1.Stop()
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		w2 := startNode(t, f.Env, "worker", nil)
		send(50, 80)
		waitUntil(t, 20*time.Second, func() bool { return lag() == 80 }, "the second worker counts 80")
		w2.Stop()
		send(80, 100)
		startNode(t, f.Env, "worker", nil)
		waitUntil(t, 20*time.Second, func() bool { return lag() == 100 }, "the third worker counts 100")

		var got []receiver.Request
		waitUntil(t, time.Minute, func() bool { got = rcv.Requests("/once"); return len(got) >= 100 }, "100 webhook deliveries")
		time.Sleep(2 * time.Second)
		got = rcv.Requests("/once")
		ids, texts := map[string]int{}, map[string]int{}
		for _, q := range got {
			ids[q.Header.Get("X-Parley-Delivery-Id")]++
			var b struct {
				Message struct{ Text string } `json:"message"`
			}
			_ = json.Unmarshal(q.Body, &b)
			texts[b.Message.Text]++
		}
		if len(got) != 100 || len(ids) != 100 || len(texts) != 100 {
			t.Fatalf("%d calls, %d delivery IDs, %d messages; want 100 of each", len(got), len(ids), len(texts))
		}
		if n := lag(); n != 100 {
			t.Fatalf("ben's unread count is %d, want 100", n)
		}
	})
}
