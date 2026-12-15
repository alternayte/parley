// Package db opens the drel engine and runs transactions with the row-level security settings of D-10.
package db

import (
	"context"
	"encoding/gob"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

func init() {
	// Keyset cursors are gob-encoded; a process that decodes a uuid cursor first needs the type registered.
	gob.Register(uuid.UUID{})
}

// Schema is the schema that holds every Parley table.
const Schema = "parley"

// DB is the runtime engine (role parley_app) plus the post-commit wake-up of event readers.
type DB struct {
	*drel.Engine
	wake atomic.Pointer[func()]
}

// WithSchema returns the DSN with search_path set to the Parley schema and application_name set to parley@<host>.
// drel quotes table names as one identifier, so the schema comes from search_path.
func WithSchema(dsn string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("parse database url: %w", err)
	}
	q := u.Query()
	q.Set("search_path", Schema)
	if q.Get("application_name") == "" {
		// Operators see which node holds a connection in pg_stat_activity.
		host, _ := os.Hostname()
		q.Set("application_name", "parley@"+host)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// WithSearchPath returns the DSN with search_path set to schema first and the Parley schema second, for a library
// that names its tables without a schema.
func WithSearchPath(dsn, schema string) (string, error) {
	dsn, err := WithSchema(dsn)
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(dsn)
	q := u.Query()
	q.Set("search_path", schema+","+Schema)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// PoolSize is the size of a node's main connection pool (API requests and background work): 8 connections per CPU,
// at least 16 and at most 64. A send holds its connection for the round trips of its transaction, not for CPU work,
// so a 4-vCPU node with the pgx default of one connection per CPU (at least 4) stops near 800 sends per second. A
// pool_max_conns parameter in the URL wins; then PoolSize returns 0.
func PoolSize(dsn string) int {
	if u, err := url.Parse(dsn); err == nil && u.Query().Has("pool_max_conns") {
		return 0
	}
	return min(64, max(16, 8*runtime.GOMAXPROCS(0)))
}

// RealtimePoolSize is the size of the pool that only the event tailer and the socket hub use: one connection per
// dispatch worker (4 per CPU, realtime.HubWorkersPerCPU) and two for the tailer. With its own pool, the delivery of events never waits behind
// API requests for a connection.
func RealtimePoolSize() int {
	return 4*runtime.GOMAXPROCS(0) + 2
}

// Open opens an engine on dsn with search_path set to the Parley schema.
func Open(ctx context.Context, dsn string, opts ...drel.Option) (*DB, error) {
	dsn, err := WithSchema(dsn)
	if err != nil {
		return nil, err
	}
	opts = append([]drel.Option{drel.WithContext(ctx)}, opts...)
	eng, err := drel.NewEngine(dsn, opts...)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	return &DB{Engine: eng}, nil
}

// OnEventCommit sets the function that runs after a transaction that appended to event_log commits.
func (d *DB) OnEventCommit(fn func()) { d.wake.Store(&fn) }

type eventMarkKey struct{}

// scopeKey holds the scope of the transaction in a context.
type scopeKey struct{}

type txScope struct{ app, reader string }

type txCacheKey struct{}

// TxCache holds values that one transaction read, so a value that several steps of a request need is read once. It
// lives as long as its transaction; a function that writes a cached row must call Forget in the same transaction.
type TxCache struct {
	mu sync.Mutex
	m  map[any]any
}

// Cache returns the cache of the transaction in ctx, or nil outside a transaction.
func Cache(ctx context.Context) *TxCache {
	c, _ := ctx.Value(txCacheKey{}).(*TxCache)
	return c
}

// Get returns the value under key. A nil cache has none.
func (c *TxCache) Get(key any) (any, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	return v, ok
}

// Put stores a value under key. A nil cache keeps nothing.
func (c *TxCache) Put(key, v any) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[any]any{}
	}
	c.m[key] = v
}

// Forget removes the value under key.
func (c *TxCache) Forget(key any) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, key)
}

// MarkEventWritten records that the transaction in ctx appended an event_log row.
func MarkEventWritten(ctx context.Context) {
	if m, ok := ctx.Value(eventMarkKey{}).(*atomic.Bool); ok {
		m.Store(true)
	}
}

// InApp runs fn in a transaction that sees only the rows of one app.
// A nested call joins the outer transaction through the same context.
func (d *DB) InApp(ctx context.Context, appID uuid.UUID, fn func(ctx context.Context) error, opts ...drel.TxOption) error {
	if appID == uuid.Nil {
		return fmt.Errorf("app id is empty")
	}
	return d.run(ctx, appID.String(), false, fn, opts...)
}

// InInstance runs fn in a transaction that sees only instance rows (no app set).
func (d *DB) InInstance(ctx context.Context, fn func(ctx context.Context) error, opts ...drel.TxOption) error {
	return d.run(ctx, "", false, fn, opts...)
}

// AsInstanceReader runs fn in a transaction that may read event_log rows of every app.
// Only the hub tailer and the dispatcher read loop use it (D-10).
func (d *DB) AsInstanceReader(ctx context.Context, fn func(ctx context.Context) error, opts ...drel.TxOption) error {
	return d.run(ctx, "", true, fn, opts...)
}

func (d *DB) run(ctx context.Context, app string, reader bool, fn func(ctx context.Context) error, opts ...drel.TxOption) error {
	readerVal := "off"
	if reader {
		readerVal = "on"
	}
	setScope := func(ctx context.Context, sc txScope) error {
		_, err := drel.MustFromContext(ctx).Exec(ctx,
			`select set_config('parley.app_id', $1, true), set_config('parley.instance_reader', $2, true)`, sc.app, sc.reader)
		if err != nil {
			return fmt.Errorf("set transaction scope: %w", err)
		}
		return nil
	}
	scope := txScope{app, readerVal}
	if _, ok := drel.FromContext(ctx); ok {
		// A nested call joins the outer transaction. Its scope holds for fn only: the outer scope comes back after
		// it, so the rest of the outer transaction keeps its row-level security.
		outer, known := ctx.Value(scopeKey{}).(txScope)
		if err := setScope(ctx, scope); err != nil {
			return err
		}
		err := fn(context.WithValue(ctx, scopeKey{}, scope))
		if known && outer != scope {
			if rerr := setScope(ctx, outer); rerr != nil && err == nil {
				err = rerr
			}
		}
		return err
	}
	mark := &atomic.Bool{}
	ctx = context.WithValue(ctx, eventMarkKey{}, mark)
	ctx = context.WithValue(ctx, txCacheKey{}, &TxCache{})
	ctx = context.WithValue(ctx, scopeKey{}, scope)
	err := d.WithTx(ctx, func(ctx context.Context) error {
		if err := setScope(ctx, scope); err != nil {
			return err
		}
		return fn(ctx)
	}, opts...)
	if err == nil && mark.Load() {
		if w := d.wake.Load(); w != nil {
			(*w)()
		}
	}
	return err
}

// InAppFunc returns a function that runs fn in a transaction of one app.
func (d *DB) InAppFunc(appID uuid.UUID) func(context.Context, func(context.Context) error) error {
	return func(ctx context.Context, fn func(context.Context) error) error { return d.InApp(ctx, appID, fn) }
}
