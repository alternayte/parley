package db

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/alternayte/drel"
	"github.com/jackc/pgx/v5"
)

// migrateLockKey serializes concurrent `parley migrate` runs (drel uses its own key for each file).
const migrateLockKey = 7283410001

// Roles are the database roles of D-10.
var Roles = []string{"parley_owner", "parley_app", "queuebox"}

// MigrateOptions configures Migrate.
type MigrateOptions struct {
	Partitions int      // dispatcher partitions at first migrate (D-24)
	Sets       []fs.FS  // migration sets of every feature, merged by version
	After      []string // statements to run after the migrations (grants of tables that a library creates)
	Log        *slog.Logger
}

// ErrNotReady names a precondition of `parley migrate` that is not met.
var ErrNotReady = errors.New("database is not ready for parley migrate")

// Migrate applies every Parley migration as parley_owner (REQ-CORE-002).
// It refuses to run when the roles of D-10 or the QueueBox schema are missing.
func Migrate(ctx context.Context, ownerDSN string, o MigrateOptions) (int, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Partitions <= 0 {
		o.Partitions = 8
	}
	dsn, err := WithSchema(ownerDSN)
	if err != nil {
		return 0, err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return 0, fmt.Errorf("connect as owner: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, int64(migrateLockKey)); err != nil {
		return 0, fmt.Errorf("migration lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, int64(migrateLockKey))
	}()

	if err := CheckRoles(ctx, conn.QueryRow); err != nil {
		return 0, err
	}
	if err := checkQueueBox(ctx, conn); err != nil {
		return 0, err
	}
	if _, err := conn.Exec(ctx, `SELECT queuebox.grant_parley_app()`); err != nil {
		return 0, fmt.Errorf("%w: grant QueueBox tables to parley_app: %v. Run deploy/sql/roles.sql again", ErrNotReady, err)
	}

	eng, err := drel.NewEngine(dsn, drel.WithMaxConns(2), drel.WithContext(ctx))
	if err != nil {
		return 0, fmt.Errorf("open owner engine: %w", err)
	}
	defer eng.Close()
	n, err := eng.ApplyMigrationsFS(ctx, o.Sets...)
	if err != nil {
		return n, fmt.Errorf("apply migrations: %w", err)
	}
	stmts := []struct {
		sql  string
		args []any
	}{
		{`GRANT SELECT ON drel_migrations TO parley_app`, nil},
		{`INSERT INTO dispatch_config (partitions) VALUES ($1) ON CONFLICT (id) DO NOTHING`, []any{o.Partitions}},
		{`SELECT ensure_event_partitions()`, nil},
	}
	for _, a := range o.After {
		stmts = append(stmts, struct {
			sql  string
			args []any
		}{a, nil})
	}
	for _, s := range stmts {
		if _, err := conn.Exec(ctx, s.sql, s.args...); err != nil {
			return n, fmt.Errorf("after migrations: %w", err)
		}
	}
	o.Log.Info("migrations applied", "count", n)
	return n, nil
}

// CheckRoles verifies that the roles of D-10 exist and that none bypasses row-level security.
func CheckRoles[R interface{ Scan(dest ...any) error }](ctx context.Context, queryRow func(ctx context.Context, sql string, args ...any) R) error {
	for _, r := range Roles {
		var super, bypass bool
		err := queryRow(ctx, `SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = $1`, r).Scan(&super, &bypass)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: role %s does not exist. Run deploy/sql/roles.sql as a database admin", ErrNotReady, r)
		}
		if err != nil {
			return fmt.Errorf("check role %s: %w", r, err)
		}
		if r != "queuebox" && (super || bypass) {
			return fmt.Errorf("%w: role %s has SUPERUSER or BYPASSRLS. Remove it: ALTER ROLE %s NOSUPERUSER NOBYPASSRLS", ErrNotReady, r, r)
		}
	}
	return nil
}

func checkQueueBox(ctx context.Context, conn *pgx.Conn) error {
	var history, outbox, inbox *string
	if err := conn.QueryRow(ctx, `SELECT to_regclass('queuebox.flyway_schema_history')::text,
	                                      to_regclass('queuebox.outbox')::text, to_regclass('queuebox.inbox')::text`).
		Scan(&history, &outbox, &inbox); err != nil {
		return fmt.Errorf("check QueueBox schema: %w", err)
	}
	if history == nil || outbox == nil || inbox == nil {
		return fmt.Errorf("%w: QueueBox has not migrated schema queuebox. Start QueueBox once (it migrates its schema), then run parley migrate", ErrNotReady)
	}
	return nil
}

// QueueBoxSchemaVersion returns the latest successful QueueBox migration version.
func QueueBoxSchemaVersion(ctx context.Context, d *DB) (string, error) {
	var v string
	err := d.QueryRow(ctx, `SELECT version FROM queuebox.flyway_schema_history WHERE success ORDER BY installed_rank DESC LIMIT 1`).Scan(&v)
	if err != nil {
		return "", fmt.Errorf("read QueueBox schema version: %w", err)
	}
	return v, nil
}
