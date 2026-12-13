package db_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/migrations"
)

func TestSCN_CORE_002_MigrateOnceWithGrantsAndRLS(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Base(t)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sets, after, done, err := migrations.All(ctx, d.OwnerDSN, "http://localhost:8080")
			if err != nil {
				errs[i] = err
				return
			}
			defer done()
			_, errs[i] = db.Migrate(ctx, d.OwnerDSN, db.MigrateOptions{Sets: sets, After: after})
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
	}

	admin := dbtest.Conn(t, d.AdminDSN)
	var applied, files int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM parley.drel_migrations`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	sets, _, done, err := migrations.All(ctx, d.OwnerDSN, "http://localhost:8080")
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	for _, set := range sets {
		files += countUp(t, set)
	}
	if applied != files {
		t.Fatalf("applied %d migrations, want %d (each once)", applied, files)
	}

	t.Run("grants", func(t *testing.T) {
		checks := []struct {
			table, priv string
			want        bool
		}{
			{"parley.event_log", "SELECT", true},
			{"parley.event_log", "INSERT", true},
			{"parley.event_log", "UPDATE", false},
			{"parley.event_log", "DELETE", false},
			{"parley.dispatch_config", "SELECT", true},
			{"parley.dispatch_config", "UPDATE", false},
			{"parley.consumer_checkpoints", "UPDATE", true},
			{"queuebox.outbox", "INSERT", true},
			{"queuebox.outbox", "SELECT", true},
			{"queuebox.outbox", "UPDATE", false},
			{"queuebox.inbox", "UPDATE", true},
			{"queuebox.inbox", "INSERT", false},
			{"queuebox.flyway_schema_history", "SELECT", true},
		}
		for _, c := range checks {
			var got bool
			if err := admin.QueryRow(ctx, `SELECT has_table_privilege('parley_app', $1, $2)`, c.table, c.priv).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("parley_app %s on %s = %v, want %v", c.priv, c.table, got, c.want)
			}
		}
		var exec bool
		if err := admin.QueryRow(ctx, `SELECT has_function_privilege('parley_app', 'parley.ensure_event_partitions()', 'EXECUTE')`).Scan(&exec); err != nil || !exec {
			t.Errorf("parley_app cannot execute ensure_event_partitions: %v", err)
		}
	})

	t.Run("no bypass", func(t *testing.T) {
		var n int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_roles WHERE rolname = ANY($1) AND (rolbypassrls OR rolsuper)`, db.Roles).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%d roles have BYPASSRLS or SUPERUSER", n)
		}
	})

	t.Run("force rls on app tables", func(t *testing.T) {
		rows, err := admin.Query(ctx, `
			SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'app_id'
			WHERE n.nspname = 'parley' AND c.relkind IN ('r', 'p') AND NOT c.relispartition
			  AND NOT (c.relrowsecurity AND c.relforcerowsecurity)`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			_ = rows.Scan(&name)
			if !db.ExemptFromRLS[name] {
				t.Errorf("table %s has app_id but no FORCE ROW LEVEL SECURITY", name)
			}
		}
	})

	t.Run("app role has no DDL", func(t *testing.T) {
		app := dbtest.Conn(t, d.AppDSN)
		for _, stmt := range []string{
			`CREATE TABLE parley.ddl_probe (id int)`,
			`ALTER TABLE parley.event_log ADD COLUMN probe int`,
			`DROP TABLE parley.consumer_checkpoints`,
			`CREATE TABLE public.ddl_probe (id int)`,
		} {
			if _, err := app.Exec(ctx, stmt); err == nil {
				t.Errorf("parley_app ran DDL: %s", stmt)
			}
		}
	})
}

func TestSCN_CORE_002_MigrateRefusesWithoutQueueBoxSchema(t *testing.T) {
	d := dbtest.RolesOnly(t)
	_, err := db.Migrate(context.Background(), d.OwnerDSN, db.MigrateOptions{Sets: migrations.Sets()})
	if !errors.Is(err, db.ErrNotReady) || !strings.Contains(err.Error(), "QueueBox has not migrated") {
		t.Fatalf("got %v, want a plain QueueBox error", err)
	}
}
