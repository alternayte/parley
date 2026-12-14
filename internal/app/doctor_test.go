package app_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/fakes/apns"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/testkit"
	"github.com/google/uuid"
)

func TestSCN_CORE_004_Doctor(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	qb := testkit.StartQueueBox(t, f.DBT, "http://127.0.0.1:1", "unused-deliver-token", nil)
	ctx := context.Background()
	store, err := files.Open(ctx, "disk:"+t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	fk := newPushFakes(t)
	testkit.Secret("apns key", fk.APNs.KeyP8)
	push := delivery.PushEnv{APNsURL: fk.APNs.URL, Client: fk.APNs.Client()}
	keyP8, keyID, teamID, bundle, env := fk.APNs.KeyP8, fk.APNs.KeyID, fk.APNs.TeamID, "test.acme.app", "sandbox"
	var providerID uuid.UUID
	f.Must(t, func(ctx context.Context) error {
		p, err := delivery.CreateProvider(ctx, f.Keys, f.Acme.ID(), "apns", delivery.ProviderInput{KeyP8: &keyP8, KeyID: &keyID,
			TeamID: &teamID, BundleID: &bundle, Environment: &env}, "test")
		if err == nil {
			providerID = p.ID
		}
		return err
	})
	in := app.DiagnoseInput{DB: f.DB, Store: store, QueueBoxURL: qb.AdminURL, HTTP: &http.Client{Timeout: 2 * time.Second}, Keys: f.Keys, Push: &push}
	names := []string{"master_key", "database", "database_roles", "row_level_security", "migrations", "queuebox_schema",
		"event_tailer", "dispatch_cursors", "queuebox", "object_store", "smtp", "push_providers"}
	byName := func(d *app.Diagnosis) map[string]app.Check {
		m := map[string]app.Check{}
		for _, c := range d.Checks {
			m[c.Name] = c
		}
		return m
	}

	t.Run("every check passes on a healthy instance", func(t *testing.T) {
		d := app.Diagnose(ctx, in)
		if !d.Pass || len(d.MigrationsPending) != 0 || d.MigrationsApplied == 0 || d.QueueBoxSchema == "" {
			t.Fatalf("diagnosis %+v", d)
		}
		got := byName(d)
		for _, n := range names {
			if c, ok := got[n]; !ok || !c.Pass {
				t.Errorf("check %s: %+v", n, c)
			}
		}
	})

	t.Run("QueueBox down and SMTP on a closed port fail their checks with reasons and the others pass", func(t *testing.T) {
		qb.Stop(t)
		defer qb.Start(t)
		host, from, tlsMode, port := "127.0.0.1", "chat@acme.test", "none", closedPort(t)
		if err := f.DB.InInstance(ctx, func(ctx context.Context) error {
			_, err := delivery.PutEmail(ctx, f.Keys, nil, delivery.EmailInput{Host: &host, Port: &port, TLS: &tlsMode, From: &from}, nil, "test")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = f.DB.InInstance(ctx, func(ctx context.Context) error { return delivery.DeleteEmail(ctx, nil, "test") })
		}()
		d := app.Diagnose(ctx, in)
		got := byName(d)
		if d.Pass || got["queuebox"].Pass || !strings.Contains(got["queuebox"].Reason, "not reachable") {
			t.Fatalf("queuebox check %+v", got["queuebox"])
		}
		if got["smtp"].Pass || !strings.Contains(got["smtp"].Reason, strconv.Itoa(port)) || !strings.Contains(got["smtp"].Reason, "Check the SMTP host and port") {
			t.Fatalf("smtp check %+v", got["smtp"])
		}
		for _, n := range []string{"database", "object_store", "master_key", "migrations"} {
			if !got[n].Pass {
				t.Errorf("check %s with QueueBox down: %+v", n, got[n])
			}
		}
	})

	t.Run("a push provider with a wrong key fails its check with a reason and one next action", func(t *testing.T) {
		wrong := apns.New()
		defer wrong.Close()
		other := wrong.KeyP8
		f.Must(t, func(ctx context.Context) error {
			_, err := delivery.UpdateProvider(ctx, f.Keys, f.Acme.ID(), providerID, delivery.ProviderInput{KeyP8: &other}, "test")
			return err
		})
		defer f.Must(t, func(ctx context.Context) error {
			_, err := delivery.UpdateProvider(ctx, f.Keys, f.Acme.ID(), providerID, delivery.ProviderInput{KeyP8: &keyP8}, "test")
			return err
		})
		c := byName(app.Diagnose(ctx, in))["push_providers"]
		if c.Pass || !strings.Contains(c.Reason, "apns provider default") || !strings.Contains(c.Reason, "Check the key ID") {
			t.Fatalf("push_providers check %+v", c)
		}
	})

	t.Run("an unapplied migration is listed", func(t *testing.T) {
		f.DBT.Admin(t, `DELETE FROM parley.drel_migrations WHERE version = '20261216000502'`)
		d := app.Diagnose(ctx, in)
		if d.Pass || !slices.Contains(d.MigrationsPending, "20261216000502") || !strings.Contains(byName(d)["migrations"].Reason, "parley migrate") {
			t.Fatalf("diagnosis %+v", d)
		}
	})

	t.Run("a cursor from the future fails the check and stops a node from starting", func(t *testing.T) {
		future := events.Cursor{Prev: "900000000:900000000:", At: time.Now().Unix()}.Encode()
		f.DBT.Admin(t, `INSERT INTO parley.consumer_checkpoints (consumer, partition, cursor) VALUES ('dispatcher', 0, '`+future+`')
			ON CONFLICT (consumer, partition) DO UPDATE SET cursor = EXCLUDED.cursor`)
		if c := byName(app.Diagnose(ctx, in))["dispatch_cursors"]; c.Pass || !strings.Contains(c.Reason, "parley dispatch reset") {
			t.Fatalf("dispatch_cursors %+v", c)
		}
		cfg := app.Config{DatabaseURL: f.DBT.AppDSN, MasterKey: base64.StdEncoding.EncodeToString(f.Master), PublicURL: "http://localhost",
			Role: "all", DispatchPartitions: 4, Storage: "disk:" + t.TempDir(), AnchorKey: testAnchorKey}
		s, err := app.New(ctx, cfg, testLogger())
		if err == nil {
			defer s.Close()
			_, err = s.Start(ctx)
		}
		if err == nil || !strings.Contains(err.Error(), "parley dispatch reset") {
			t.Fatalf("start with a future cursor: %v", err)
		}

		// An event of the old history whose transaction ID is ahead of this cluster (a restored backup of a cluster
		// with more transactions): after the reset it is in the past, so nothing waits for it or sends it again.
		f.DBT.Admin(t, `INSERT INTO parley.event_log (xid, kind, dispatch_partition, created_at) VALUES ('900000001', 'message.new', 0, now() - interval '10 minutes')`)

		// parley dispatch reset: the node starts, and a client cursor from before the reset gets resync_required.
		before := events.Cursor{Prev: "1:1:", At: time.Now().Add(-time.Minute).Unix()}.Encode()
		owner, err := db.Open(ctx, f.DBT.OwnerDSN)
		if err != nil {
			t.Fatal(err)
		}
		defer owner.Close()
		if err := owner.AsInstanceReader(ctx, func(ctx context.Context) error {
			_, err := events.Reset(ctx, delivery.Consumer)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if c := byName(app.Diagnose(ctx, in))["dispatch_cursors"]; !c.Pass {
			t.Fatalf("dispatch_cursors after reset %+v", c)
		}
		if c := byName(app.Diagnose(ctx, in))["event_tailer"]; !c.Pass {
			t.Fatalf("event_tailer after reset with an event of the old history %+v", c)
		}
		n := startNode(t, f.Env, "all", nil)
		n.server(t, f.Acme).must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "r1", "members": members("ana")})
		p := n.user(t, f.Acme, testkit.ID("ana")).do("POST", "/v1/sync", map[string]any{"channel_cids": []string{"messaging:r1"}, "cursor": before})
		if p.Status != http.StatusConflict || !strings.Contains(string(p.Body), "resync_required") {
			t.Fatalf("sync with a cursor from before the reset: %d %s", p.Status, p.Body)
		}
	})
}
