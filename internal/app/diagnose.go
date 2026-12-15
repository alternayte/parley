package app

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/migrations"
	"github.com/alternayte/parley/internal/outbound"
)

// Diagnosis is the result of every check of §17, for `parley doctor` and GET /v1/admin/status.
type Diagnosis struct {
	Pass               bool     `json:"pass" doc:"True when every check passes"`
	Version            string   `json:"version"`
	Edition            string   `json:"edition" enum:"community,enterprise" doc:"enterprise when the binary has the ee features"`
	Checks             []Check  `json:"checks"`
	MigrationsApplied  int      `json:"migrations_applied"`
	MigrationsPending  []string `json:"migrations_pending" doc:"Versions that parley migrate would apply"`
	QueueBoxSchema     string   `json:"queuebox_schema,omitempty" doc:"The latest QueueBox migration version"`
	DispatchLagSeconds float64  `json:"dispatch_lag_seconds" doc:"Age of the oldest event that the dispatcher has not passed"`
}

// MaxDispatchLag is the lag over which the event tailer check fails.
const MaxDispatchLag = 60 * time.Second

// DiagnoseInput is what Diagnose checks. A nil field is a dependency the caller could not open; its check fails
// with the reason in its Err field.
type DiagnoseInput struct {
	DB          *db.DB
	DBErr       error
	MasterKey   error
	Store       files.Store
	StoreErr    error
	QueueBoxURL string
	HTTP        *http.Client
	// Keys opens the instance SMTP settings; nil when the master key did not load.
	Keys *apps.Keyring
	// RootCAs are the roots of the SMTP check (system roots and PARLEY_EXTRA_CA_FILE).
	RootCAs *x509.CertPool
	// Push reaches the push services for the push provider check; nil leaves the check out.
	Push *delivery.PushEnv
}

// Diagnose runs every check of §17 and reports pass or fail with a reason for each.
func Diagnose(ctx context.Context, in DiagnoseInput) *Diagnosis {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out := &Diagnosis{Version: Version, Edition: Edition(), MigrationsPending: []string{}}
	add := func(name string, err error) {
		c := Check{Name: name, Pass: err == nil}
		if err != nil {
			c.Reason = err.Error()
		}
		out.Checks = append(out.Checks, c)
	}
	add("master_key", in.MasterKey)

	d := in.DB
	if d == nil {
		err := in.DBErr
		if err == nil {
			err = errors.New("PARLEY_DATABASE_URL is not set")
		}
		add("database", err)
	} else {
		add("database", d.Ping(ctx))
		add("database_roles", d.InInstance(ctx, func(ctx context.Context) error { return db.CheckRoles(ctx, drel.MustFromContext(ctx).QueryRow) }))
		add("row_level_security", d.InInstance(ctx, checkRLS))
		add("migrations", d.InInstance(ctx, func(ctx context.Context) error {
			applied, pending, err := migrationState(ctx)
			out.MigrationsApplied, out.MigrationsPending = applied, pending
			if err != nil {
				return err
			}
			if len(pending) > 0 {
				return fmt.Errorf("%d migrations are not applied: run parley migrate", len(pending))
			}
			return nil
		}))
		add("queuebox_schema", func() error {
			v, err := db.QueueBoxSchemaVersion(ctx, d)
			if err != nil {
				return fmt.Errorf("QueueBox has not migrated schema queuebox: start QueueBox so that it migrates it (%v)", err)
			}
			out.QueueBoxSchema = v
			return nil
		}())
		add("event_tailer", d.AsInstanceReader(ctx, func(ctx context.Context) error {
			lag, err := events.Lag(ctx, delivery.Consumer)
			if err != nil {
				return err
			}
			out.DispatchLagSeconds = lag.Seconds()
			if lag > MaxDispatchLag {
				return fmt.Errorf("the dispatcher is %s behind: check that a worker node runs and look for dispatcher errors in its log", lag.Round(time.Second))
			}
			return nil
		}))
		add("dispatch_cursors", checkCursors(ctx, d))
		if in.Keys == nil {
			add("smtp", errors.New("the master key is needed to read the SMTP settings"))
		} else {
			add("smtp", delivery.CheckEmail(ctx, in.Keys, func(ctx context.Context, fn func(context.Context) error) error {
				return d.InInstance(ctx, fn)
			}, delivery.Mailer{RootCAs: in.RootCAs}))
			if in.Push != nil {
				add("push_providers", checkPushProviders(ctx, d, in.Keys, *in.Push, in.RootCAs))
			}
		}
	}

	add("queuebox", checkQueueBoxHealth(ctx, in.HTTP, in.QueueBoxURL))

	if in.Store == nil {
		err := in.StoreErr
		if err == nil {
			err = errors.New("no object store is open: check PARLEY_STORAGE")
		}
		add("object_store", err)
	} else {
		add("object_store", checkStore(ctx, in.Store))
	}

	out.Pass = !slices.ContainsFunc(out.Checks, func(c Check) bool { return !c.Pass })
	return out
}

// checkRLS fails when an app table (a table with app_id) lacks forced row-level security.
func checkRLS(ctx context.Context) error {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `
		SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'app_id'
		WHERE n.nspname = 'parley' AND c.relkind IN ('r', 'p') AND NOT c.relispartition
		  AND NOT (c.relrowsecurity AND c.relforcerowsecurity) ORDER BY 1`)
	if err != nil {
		return fmt.Errorf("read tables: %w", err)
	}
	defer rows.Close()
	var bad []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if !db.IsExemptFromRLS(name) {
			bad = append(bad, name)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(bad) > 0 {
		return fmt.Errorf("tables without forced row-level security: %v; run parley migrate as parley_owner", bad)
	}
	return nil
}

// PendingMigrations lists the shipped migration versions that the database has not applied.
func PendingMigrations(ctx context.Context, d *db.DB) ([]string, error) {
	var pending []string
	err := d.InInstance(ctx, func(ctx context.Context) error {
		var err error
		_, pending, err = migrationState(ctx)
		return err
	})
	return pending, err
}

func migrationState(ctx context.Context) (int, []string, error) {
	want, err := migrations.Versions()
	if err != nil {
		return 0, nil, err
	}
	have := map[string]bool{}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT version FROM drel_migrations`)
	if err != nil {
		return 0, want, fmt.Errorf("migrations are not applied: run parley migrate")
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return 0, nil, err
		}
		have[v] = true
	}
	pending := []string{}
	for _, v := range want {
		if !have[v] {
			pending = append(pending, v)
		}
	}
	slices.Sort(pending)
	return len(have), pending, rows.Err()
}

func checkQueueBoxHealth(ctx context.Context, client *http.Client, base string) error {
	if base == "" {
		return errors.New("PARLEY_QUEUEBOX_URL is not set: set it to the QueueBox HTTP address")
	}
	if client == nil {
		client = internalClient(3 * time.Second)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health/ready", nil)
	if err != nil {
		return fmt.Errorf("PARLEY_QUEUEBOX_URL is not a URL: %w", err)
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("QueueBox is not reachable at %s: %v", base, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("QueueBox health at %s is HTTP %d", base, res.StatusCode)
	}
	return nil
}

// internalClient calls services of the instance itself (QueueBox): never through the outbound proxy (C-07 covers
// calls that leave the instance).
func internalClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil, MaxIdleConns: 4, IdleConnTimeout: 30 * time.Second}}
}

// checkStore writes, reads and deletes one small object.
func checkStore(ctx context.Context, s files.Store) error {
	key := "doctor/" + uuid.NewString()
	body := []byte("parley doctor")
	if err := s.Put(ctx, key, bytes.NewReader(body), int64(len(body)), "text/plain"); err != nil {
		return fmt.Errorf("the object store is not writable: %w", err)
	}
	r, err := s.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("the object store cannot read back an object: %w", err)
	}
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || !bytes.Equal(got, body) {
		return fmt.Errorf("the object store returned other bytes than were written")
	}
	if err := s.Delete(ctx, key); err != nil {
		return fmt.Errorf("the object store cannot delete an object: %w", err)
	}
	return nil
}

// checkPushProviders tests the credentials of every push provider of every app: APNs and FCM with a call that
// sends nothing to a phone, Web Push offline. It passes when no provider is set.
func checkPushProviders(ctx context.Context, d *db.DB, keys *apps.Keyring, env delivery.PushEnv, roots *x509.CertPool) error {
	var list []*apps.App
	if err := d.InInstance(ctx, func(ctx context.Context) error {
		var err error
		list, err = apps.List(ctx)
		return err
	}, drel.WithReadOnly()); err != nil {
		return err
	}
	dl := &delivery.Deliverer{DB: d, Keys: keys, Guard: &outbound.Guard{RootCAs: roots}, Push: env}
	var bad []string
	for _, a := range list {
		var providers []*delivery.Provider
		if err := d.InApp(ctx, a.ID(), func(ctx context.Context) error {
			var err error
			providers, err = delivery.ListProviders(ctx, a.ID())
			return err
		}, drel.WithReadOnly()); err != nil {
			return err
		}
		for _, p := range providers {
			res, err := dl.TestProvider(ctx, a.ID(), p.ID, "")
			if err != nil {
				return err
			}
			if !res.OK {
				bad = append(bad, fmt.Sprintf("app %s, %s provider %s: %s %s", a.Name, p.Kind, p.Name, res.Error, res.NextAction))
			}
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}
