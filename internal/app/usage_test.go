package app_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/testkit"
	"github.com/alternayte/parley/internal/usage"
	"github.com/alternayte/parley/internal/users"
)

type usageDay struct {
	AppID           string `json:"app_id"`
	Day             string `json:"day"`
	MAUNew          int    `json:"mau_new"`
	MAU             int    `json:"mau"`
	PeakConnections int    `json:"peak_connections"`
	Messages        int64  `json:"messages"`
	StorageBytes    int64  `json:"storage_bytes"`
}

func TestSCN_OPS_004_UsageMetering(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	var clock atomic.Value
	now := time.Now().UTC()
	day1 := now.AddDate(0, 0, -1)
	clock.Store(now)
	// The api role runs no jobs: the test runs the usage jobs' functions itself.
	n := startNode(t, f.Env, "api", func(s *app.Server) { s.Auth.Now = func() time.Time { return clock.Load().(time.Time) } })
	srv := n.server(t, f.Acme)

	var list []map[string]any
	for i := 1; i <= 30; i++ {
		list = append(list, map[string]any{"id": fmt.Sprintf("usage_%02d", i), "name": fmt.Sprintf("Usage %d", i)})
	}
	srv.must(http.StatusOK, "POST", "/v1/users", map[string]any{"users": list})
	active := func(at time.Time, from, to int) {
		t.Helper()
		clock.Store(at)
		for i := from; i <= to; i++ {
			tok, err := auth.SignUserToken(f.Acme.Secret, ids.UserID(fmt.Sprintf("usage_%02d", i)), time.Hour, at)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 { // a second request in the month counts nothing
				n.as(t, f.Acme, tok).must(http.StatusOK, "GET", "/v1/me", nil)
			}
		}
	}
	active(day1, 1, 20)
	active(now, 11, 30)

	// Three messages today; the first two move to day 1 in the event log.
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "usage",
		"members": []map[string]string{{"user_id": "usage_01"}, {"user_id": "usage_02"}}})
	for i := range 3 {
		srv.must(http.StatusOK, "POST", "/v1/channels/messaging/usage/messages", map[string]any{"text": fmt.Sprintf("m%d", i), "user_id": "usage_01"})
	}
	ctx := context.Background()
	admin := dbtest.Conn(t, f.DBT.AdminDSN)
	if _, err := admin.Exec(ctx, `UPDATE parley.event_log SET created_at = created_at - interval '1 day'
		WHERE id IN (SELECT id FROM parley.event_log WHERE app_id = $1 AND kind = 'message.new' ORDER BY id LIMIT 2)`, f.Acme.ID()); err != nil {
		t.Fatal(err)
	}
	up := srv.upload("messaging:usage", "notes.txt", bytes.Repeat([]byte("usage "), 100))
	if up.Status != http.StatusOK {
		t.Fatalf("upload: %d %s", up.Status, up.Body)
	}

	// Three sockets now, then two: the peak of the day stays 3.
	s1 := connect(t, n, f.Acme, ids.UserID("usage_01"))
	s2 := connect(t, n, f.Acme, ids.UserID("usage_01"))
	connect(t, n, f.Acme, ids.UserID("usage_02"))
	waitConnections := func(want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var got int
			f.InApp(t, f.Acme, func(ctx context.Context) error {
				var err error
				got, err = users.Connections(ctx, f.Acme.ID())
				return err
			})
			if got == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("connections %d, want %d", got, want)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	waitConnections(3)
	f.InApp(t, f.Acme, func(ctx context.Context) error { return usage.SamplePeak(ctx, f.Acme.ID(), now) })
	_ = s1.conn.CloseNow()
	_ = s2.conn.CloseNow()
	waitConnections(1)
	f.InApp(t, f.Acme, func(ctx context.Context) error {
		if err := usage.SamplePeak(ctx, f.Acme.ID(), now); err != nil {
			return err
		}
		if err := usage.Rollup(ctx, f.Acme.ID(), day1, now); err != nil {
			return err
		}
		if err := usage.Rollup(ctx, f.Acme.ID(), now, now); err != nil {
			return err
		}
		return usage.Rollup(ctx, f.Acme.ID(), now, now) // a second run changes nothing
	})
	// The other app's activity stays out of acme's usage.
	n.user(t, f.Other, ids.UserID("mallory")).must(http.StatusOK, "GET", "/v1/me", nil)
	f.InApp(t, f.Other, func(ctx context.Context) error { return usage.Rollup(ctx, f.Other.ID(), now, now) })

	want1 := usageDay{AppID: f.Acme.ID().String(), Day: day1.Format(time.DateOnly), MAUNew: 20, MAU: 20, Messages: 2}
	want2 := usageDay{AppID: f.Acme.ID().String(), Day: now.Format(time.DateOnly), MAUNew: 10, MAU: 30, PeakConnections: 3, Messages: 1, StorageBytes: 600}
	if day1.Month() != now.Month() { // a new month counts every user of the day again
		want2.MAUNew, want2.MAU = 20, 20
	}
	from, to := day1.Format(time.DateOnly), now.Format(time.DateOnly)

	var page struct{ Days []usageDay }
	srv.must(http.StatusOK, "GET", "/v1/usage?from="+from+"&to="+to, nil).Decode(t, &page)
	if len(page.Days) != 2 || page.Days[0] != want1 || page.Days[1] != want2 {
		t.Fatalf("usage %+v, want %+v and %+v", page.Days, want1, want2)
	}

	adm := dashboardClient(t, n, "usage-admin@example.com", true)
	r := adm.must(http.StatusOK, "GET", "/v1/admin/usage?from="+from+"&to="+to, nil)
	if ct := r.Header.Get("Content-Type"); ct != "application/x-ndjson" {
		t.Fatalf("content type %q", ct)
	}
	var lines []usageDay
	sc := bufio.NewScanner(bytes.NewReader(r.Body))
	for sc.Scan() {
		var d usageDay
		if err := json.Unmarshal(sc.Bytes(), &d); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		lines = append(lines, d)
	}
	var acme []usageDay
	others := 0
	for _, d := range lines {
		if d.AppID == f.Acme.ID().String() {
			acme = append(acme, d)
		} else if d.AppID == f.Other.ID().String() {
			others++
		}
	}
	if len(acme) != 2 || acme[0] != want1 || acme[1] != want2 || others != 1 {
		t.Fatalf("NDJSON %+v", lines)
	}
	one := adm.must(http.StatusOK, "GET", "/v1/admin/usage?from="+from+"&to="+to+"&app_id="+f.Other.ID().String(), nil)
	if bytes.Count(one.Body, []byte("\n")) != 1 || bytes.Contains(one.Body, []byte(f.Acme.ID().String())) {
		t.Fatalf("one app: %s", one.Body)
	}
	checkProblem(t, srv.do("GET", "/v1/admin/usage", nil), http.StatusForbidden, "forbidden")
	checkProblem(t, n.user(t, f.Acme, "usage_01").do("GET", "/v1/usage", nil), http.StatusForbidden, "forbidden")
	checkProblem(t, srv.do("GET", "/v1/usage?from="+to+"&to="+from, nil), http.StatusBadRequest, "validation_failed")
}
