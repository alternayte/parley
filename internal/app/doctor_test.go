package app_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_CORE_004_Doctor(t *testing.T) {
	f := testkit.NewFixture(t)
	qb := testkit.StartQueueBox(t, f.DBT, "http://127.0.0.1:1", "unused-deliver-token", nil)
	ctx := context.Background()
	store, err := files.Open(ctx, "disk:"+t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	in := app.DiagnoseInput{DB: f.DB, Store: store, QueueBoxURL: qb.AdminURL, HTTP: &http.Client{Timeout: 2 * time.Second}}
	names := []string{"master_key", "database", "database_roles", "row_level_security", "migrations", "queuebox_schema",
		"event_tailer", "dispatch_cursors", "queuebox", "object_store"}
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

	t.Run("QueueBox down fails its check with a reason and the others pass", func(t *testing.T) {
		qb.Stop(t)
		defer qb.Start(t)
		d := app.Diagnose(ctx, in)
		got := byName(d)
		if d.Pass || got["queuebox"].Pass || !strings.Contains(got["queuebox"].Reason, "not reachable") {
			t.Fatalf("queuebox check %+v", got["queuebox"])
		}
		for _, n := range []string{"database", "object_store", "master_key", "migrations"} {
			if !got[n].Pass {
				t.Errorf("check %s with QueueBox down: %+v", n, got[n])
			}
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
	})
}
