// Package dbtest starts PostgreSQL in a container for integration tests (layer I).
//
// One container runs per test process. A template database holds the roles of deploy/sql/roles.sql and the
// QueueBox schema (migrated by the released QueueBox image); a second template adds every Parley migration.
// Each test gets its own database cloned from a template.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	stdlog "log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tclog "github.com/testcontainers/testcontainers-go/log"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/migrations"
)

// Images used by the harness.
const (
	PostgresImage = "postgres:17-alpine"
	QueueBoxImage = "ghcr.io/alternayte/queuebox:0.9.2"
	// Password is the password of every test role.
	Password = "test"
)

type cluster struct {
	pg      *tcpostgres.PostgresContainer
	host    string
	port    string
	baseErr error
	fullErr error
	base    sync.Once
	full    sync.Once
}

var (
	once   sync.Once
	shared *cluster
	start  error
)

func get(t testing.TB) *cluster {
	t.Helper()
	once.Do(func() {
		if os.Getenv("PARLEY_TEST_VERBOSE") == "" {
			tclog.SetDefault(stdlog.New(io.Discard, "", 0))
		}
		ctx := context.Background()
		pg, err := tcpostgres.Run(ctx, PostgresImage,
			tcpostgres.WithUsername("postgres"), tcpostgres.WithPassword(Password), tcpostgres.WithDatabase("postgres"),
			// Parallel tests each start nodes with several pools on one cluster.
			testcontainers.WithCmd("postgres", "-c", "fsync=off", "-c", "max_connections=1000"),
			testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(60*time.Second)),
		)
		if err != nil {
			start = fmt.Errorf("start postgres: %w", err)
			return
		}
		roles, err := os.ReadFile(filepath.Join(repoRoot(), "deploy", "sql", "roles.sql"))
		if err != nil {
			start = err
			return
		}
		if err := pg.CopyToContainer(ctx, roles, "/tmp/roles.sql", 0o644); err != nil {
			start = fmt.Errorf("copy roles.sql: %w", err)
			return
		}
		host, err := pg.Host(ctx)
		if err != nil {
			start = err
			return
		}
		port, err := pg.MappedPort(ctx, "5432/tcp")
		if err != nil {
			start = err
			return
		}
		shared = &cluster{pg: pg, host: host, port: port.Port()}
	})
	if start != nil {
		t.Fatalf("dbtest: %v", start)
	}
	return shared
}

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..")
}

func (c *cluster) dsn(user, database string) string {
	return fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, Password, c.host, c.port, database)
}

func (c *cluster) admin(ctx context.Context, sql string) error {
	conn, err := pgx.Connect(ctx, c.dsn("postgres", "postgres"))
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, sql)
	return err
}

func (c *cluster) psql(ctx context.Context, database, file string) error {
	code, out, err := c.pg.Exec(ctx, []string{"psql", "-U", "postgres", "-d", database, "-v", "ON_ERROR_STOP=1",
		"-v", "owner_password=" + Password, "-v", "app_password=" + Password, "-v", "queuebox_password=" + Password, "-f", file})
	if err != nil {
		return err
	}
	if code != 0 {
		b, _ := io.ReadAll(out)
		return fmt.Errorf("psql %s exited %d: %s", file, code, b)
	}
	return nil
}

// buildBase makes template tpl_base: roles.sql and the QueueBox schema.
func (c *cluster) buildBase(ctx context.Context) error {
	if err := c.admin(ctx, `CREATE DATABASE tpl_base`); err != nil {
		return fmt.Errorf("create tpl_base: %w", err)
	}
	if err := c.psql(ctx, "tpl_base", "/tmp/roles.sql"); err != nil {
		return err
	}
	return c.queueboxMigrate(ctx, "tpl_base")
}

func (c *cluster) queueboxMigrate(ctx context.Context, database string) error {
	qb, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image: QueueBoxImage,
			Cmd:   []string{"migrate"},
			Env: map[string]string{
				"QUEUEBOX_DATABASE_URL":      "jdbc:postgresql://localhost:5432/" + database + "?currentSchema=queuebox",
				"QUEUEBOX_DATABASE_USERNAME": "queuebox",
				"QUEUEBOX_DATABASE_PASSWORD": Password,
			},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.NetworkMode = container.NetworkMode("container:" + c.pg.GetContainerID())
			},
			WaitingFor: wait.ForExit().WithExitTimeout(3 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		return fmt.Errorf("queuebox migrate: %w", err)
	}
	defer func() { _ = qb.Terminate(context.WithoutCancel(ctx)) }()
	state, err := qb.State(ctx)
	if err != nil {
		return err
	}
	if state.ExitCode != 0 {
		logs, _ := qb.Logs(ctx)
		b, _ := io.ReadAll(logs)
		return fmt.Errorf("queuebox migrate exited %d: %s", state.ExitCode, tail(string(b), 2000))
	}
	return nil
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// buildFull makes template tpl_full: tpl_base plus every Parley migration.
func (c *cluster) buildFull(ctx context.Context) error {
	if err := c.admin(ctx, `CREATE DATABASE tpl_full TEMPLATE tpl_base`); err != nil {
		return fmt.Errorf("create tpl_full: %w", err)
	}
	owner := c.dsn("parley_owner", "tpl_full")
	sets, after, done, err := migrations.All(ctx, owner)
	if err != nil {
		return err
	}
	defer done()
	if _, err := db.Migrate(ctx, owner, db.MigrateOptions{Partitions: 4, Sets: sets, After: after}); err != nil {
		return err
	}
	return nil
}

// Database is one test database.
type Database struct {
	Name     string
	AdminDSN string // superuser, for test assertions only
	OwnerDSN string // parley_owner
	AppDSN   string // parley_app
}

// Base returns a database with the roles and the QueueBox schema, before `parley migrate`.
func Base(t testing.TB) *Database {
	t.Helper()
	c := get(t)
	c.base.Do(func() { c.baseErr = c.buildBase(context.Background()) })
	if c.baseErr != nil {
		t.Fatalf("dbtest: %v", c.baseErr)
	}
	return c.clone(t, "tpl_base")
}

// New returns a fully migrated database.
func New(t testing.TB) *Database {
	t.Helper()
	c := get(t)
	c.base.Do(func() { c.baseErr = c.buildBase(context.Background()) })
	if c.baseErr != nil {
		t.Fatalf("dbtest: %v", c.baseErr)
	}
	c.full.Do(func() { c.fullErr = c.buildFull(context.Background()) })
	if c.fullErr != nil {
		t.Fatalf("dbtest: %v", c.fullErr)
	}
	return c.clone(t, "tpl_full")
}

// Empty returns an empty database with no roles applied in it.
func Empty(t testing.TB) *Database {
	t.Helper()
	return get(t).clone(t, "template1")
}

var cloneMu sync.Mutex

func (c *cluster) clone(t testing.TB, template string) *Database {
	t.Helper()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "t_" + strings.ToLower(hex.EncodeToString(b))
	cloneMu.Lock()
	err := c.admin(context.Background(), fmt.Sprintf(`CREATE DATABASE %s TEMPLATE %s`, name, template))
	cloneMu.Unlock()
	if err != nil {
		t.Fatalf("dbtest: clone %s: %v", template, err)
	}
	t.Cleanup(func() {
		_ = c.admin(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, name))
	})
	return &Database{
		Name:     name,
		AdminDSN: c.dsn("postgres", name),
		OwnerDSN: c.dsn("parley_owner", name),
		AppDSN:   c.dsn("parley_app", name),
	}
}

// Open opens the runtime engine as parley_app and closes it at the end of the test.
func (d *Database) Open(t testing.TB) *db.DB {
	t.Helper()
	eng, err := db.Open(context.Background(), d.AppDSN)
	if err != nil {
		t.Fatalf("dbtest: open: %v", err)
	}
	t.Cleanup(eng.Close)
	return eng
}

// Admin runs sql as the superuser in this database.
func (d *Database) Admin(t testing.TB, sql string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), d.AdminDSN)
	if err != nil {
		t.Fatalf("dbtest: admin connect: %v", err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("dbtest: admin exec: %v", err)
	}
}

// Conn opens a pgx connection with the given DSN; the test closes it.
func Conn(t testing.TB, dsn string) *pgx.Conn {
	t.Helper()
	dsn, err := db.WithSchema(dsn)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatalf("dbtest: connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// RolesOnly returns a database where deploy/sql/roles.sql ran but QueueBox never migrated.
func RolesOnly(t testing.TB) *Database {
	t.Helper()
	c := get(t)
	d := c.clone(t, "template1")
	if err := c.psql(context.Background(), d.Name, "/tmp/roles.sql"); err != nil {
		t.Fatalf("dbtest: roles.sql: %v", err)
	}
	return d
}

// HostPort returns the host-side port of the PostgreSQL container, for companions that run in containers of their
// own and reach it through host.docker.internal.
func (d *Database) HostPort(t testing.TB) string {
	t.Helper()
	return get(t).port
}
