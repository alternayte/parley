// Package backup is `parley backup` and `parley restore` (§15.5, §17): a pg_dump of the one database, the object
// store and the key files, with a manifest that `restore --verify` compares the restored content against.
//
// Both commands use the database admin connection: every app table has forced row-level security and no Parley
// role may bypass it, so only a database admin reads every row.
package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/files"
)

// Format is the version of the backup folder layout.
const Format = 1

// Manifest describes a backup.
type Manifest struct {
	Format    int                  `json:"format"`
	Version   string               `json:"version" doc:"The Parley version that made the backup"`
	CreatedAt time.Time            `json:"created_at"`
	Tables    map[string]TableStat `json:"tables" doc:"Row count and content hash of every table, by schema.table"`
	Objects   map[string]string    `json:"objects" doc:"SHA-256 of every object, by key"`
	Keys      map[string]string    `json:"keys" doc:"SHA-256 of each key file, to check that a restore uses the same keys"`
}

// TableStat is the content of one table: its row count and an order-free sum of row hashes.
type TableStat struct {
	Rows int64  `json:"rows"`
	Hash string `json:"hash"`
}

// Keys are the key files of an instance. Each is a path, or the value itself when the instance has no file.
type Keys struct {
	MasterFile, Master string
	AnchorFile, Anchor string
}

// read returns the key files by name in the backup.
func (k Keys) read() (map[string][]byte, error) {
	out := map[string][]byte{}
	for name, kv := range map[string][2]string{"master_key": {k.MasterFile, k.Master}, "anchor_key": {k.AnchorFile, k.Anchor}} {
		switch {
		case kv[0] != "":
			b, err := os.ReadFile(kv[0])
			if err != nil {
				return nil, fmt.Errorf("read the %s file: %w", name, err)
			}
			out[name] = b
		case kv[1] != "":
			out[name] = []byte(kv[1] + "\n")
		}
	}
	if _, ok := out["master_key"]; !ok {
		return nil, errors.New("no master key: set PARLEY_MASTER_KEY_FILE or PARLEY_MASTER_KEY")
	}
	return out, nil
}

// Options are the inputs of Backup and Restore.
type Options struct {
	AdminURL string // a database admin connection to the Parley database
	Dir      string
	Store    files.Store
	Keys     Keys
	Version  string
	Log      io.Writer
}

func (o Options) logf(format string, a ...any) {
	if o.Log != nil {
		_, _ = fmt.Fprintf(o.Log, format+"\n", a...)
	}
}

// session sets the text forms that the row hashes depend on.
const session = `SET TimeZone = 'UTC'; SET DateStyle = 'ISO, YMD'; SET IntervalStyle = 'postgres'; SET extra_float_digits = 3; SET bytea_output = 'hex'`

func connect(ctx context.Context, url string) (*pgx.Conn, error) {
	if url == "" {
		return nil, errors.New("PARLEY_ADMIN_DATABASE_URL is not set: set it to a database admin connection URL (the role must read every row)")
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("connect with the admin connection: %w", err)
	}
	if _, err := conn.Exec(ctx, session); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	return conn, nil
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// tableStats counts and hashes every table of schemas parley and queuebox (partitions through their parent).
func tableStats(ctx context.Context, q querier) (map[string]TableStat, error) {
	rows, err := q.Query(ctx, `
		SELECT n.nspname, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname IN ('parley', 'queuebox') AND c.relkind IN ('r', 'p') AND NOT c.relispartition ORDER BY 1, 2`)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	var names [][2]string
	for rows.Next() {
		var n [2]string
		if err := rows.Scan(&n[0], &n[1]); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]TableStat{}
	for _, n := range names {
		table := pgx.Identifier{n[0], n[1]}.Sanitize()
		var st TableStat
		err := q.QueryRow(ctx, `SELECT count(*), coalesce(sum(('x' || substr(md5(t::text), 1, 15))::bit(60)::bigint::numeric), 0)::text
			FROM `+table+` t`).Scan(&st.Rows, &st.Hash)
		if err != nil {
			return nil, fmt.Errorf("hash %s: %w", table, err)
		}
		out[n[0]+"."+n[1]] = st
	}
	return out, nil
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Backup writes database.dump, objects/, keys/ and manifest.json into a new folder. The dump and the manifest
// come from one snapshot.
func Backup(ctx context.Context, o Options) (*Manifest, error) {
	if _, err := exec.LookPath("pg_dump"); err != nil {
		return nil, errors.New("pg_dump is not on PATH: install the PostgreSQL client of the server's major version")
	}
	if entries, err := os.ReadDir(o.Dir); err == nil && len(entries) > 0 {
		return nil, fmt.Errorf("%s is not empty: give a new folder", o.Dir)
	}
	for _, d := range []string{o.Dir, filepath.Join(o.Dir, "objects"), filepath.Join(o.Dir, "keys")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	m := &Manifest{Format: Format, Version: o.Version, CreatedAt: time.Now().UTC(), Objects: map[string]string{}, Keys: map[string]string{}}

	conn, err := connect(ctx, o.AdminURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var snapshot string
	if err := tx.QueryRow(ctx, `SELECT pg_export_snapshot()`).Scan(&snapshot); err != nil {
		return nil, fmt.Errorf("export a snapshot: %w", err)
	}
	o.logf("dumping the database")
	dump := exec.CommandContext(ctx, "pg_dump", "--format=custom", "--snapshot="+snapshot, "--file="+filepath.Join(o.Dir, "database.dump"), "--dbname="+o.AdminURL)
	if out, err := dump.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("pg_dump: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if m.Tables, err = tableStats(ctx, tx); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	o.logf("copying the object store")
	err = o.Store.List(ctx, func(key string) error {
		sum, err := copyOut(ctx, o.Store, key, filepath.Join(o.Dir, "objects", filepath.FromSlash(key)))
		if errors.Is(err, files.ErrNoObject) {
			return nil // deleted after the listing
		}
		if err != nil {
			return err
		}
		m.Objects[key] = sum
		return nil
	})
	if err != nil {
		return nil, err
	}

	keys, err := o.Keys.read()
	if err != nil {
		return nil, err
	}
	for name, b := range keys {
		if err := os.WriteFile(filepath.Join(o.Dir, "keys", name), b, 0o600); err != nil {
			return nil, err
		}
		m.Keys[name] = sha(b)
	}

	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(o.Dir, "manifest.json"), b, 0o600); err != nil {
		return nil, err
	}
	return m, nil
}

func copyOut(ctx context.Context, s files.Store, key, path string) (string, error) {
	r, err := s.Get(ctx, key)
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close() }()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), r); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("copy object %s: %w", key, err)
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ReadManifest reads manifest.json of a backup folder.
func ReadManifest(dir string) (*Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("%s is not a Parley backup: %w", dir, err)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("manifest.json: %w", err)
	}
	if m.Format != Format {
		return nil, fmt.Errorf("the backup has format %d; this Parley reads format %d", m.Format, Format)
	}
	return &m, nil
}

// Diff lists the differences between the content of a backup and a restored database or store.
func Diff(want, got *Manifest) []string {
	out := []string{}
	for _, name := range sortedKeys(want.Tables) {
		w, g := want.Tables[name], got.Tables[name]
		if w != g {
			out = append(out, fmt.Sprintf("table %s: backup %d rows (%s), restored %d rows (%s)", name, w.Rows, w.Hash, g.Rows, g.Hash))
		}
	}
	for _, name := range sortedKeys(got.Tables) {
		if _, ok := want.Tables[name]; !ok {
			out = append(out, "table "+name+" is not in the backup")
		}
	}
	if got.Objects != nil {
		for _, key := range sortedKeys(want.Objects) {
			if got.Objects[key] != want.Objects[key] {
				out = append(out, "object "+key+" differs or is missing")
			}
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
