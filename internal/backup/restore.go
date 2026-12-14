package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/events"
)

// RestoreResult is what Restore did.
type RestoreResult struct {
	Tables   int      `json:"tables"`
	Objects  int      `json:"objects"`
	Verified bool     `json:"verified"`
	Diff     []string `json:"diff" doc:"Differences between the backup and the restored content; empty when they are equal"`
	Skipped  int64    `json:"skipped_events" doc:"Events that were not dispatched when the backup was made"`
}

// ErrDiffers is a verified restore whose content is not equal to the backup.
var ErrDiffers = errors.New("the restored content is not equal to the backup")

// Restore loads a backup into an empty database and object store in the order of §17: after deploy/sql/roles.sql
// and before QueueBox, parley migrate and the nodes. With verify it compares every table and object with the
// manifest. It writes the key files to the configured key file paths, and resets the dispatcher cursors, which
// belong to the snapshot history of the old cluster.
func Restore(ctx context.Context, o Options, verify bool) (*RestoreResult, error) {
	m, err := ReadManifest(o.Dir)
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("pg_restore"); err != nil {
		return nil, errors.New("pg_restore is not on PATH: install the PostgreSQL client of the server's major version")
	}
	if err := checkKeys(o, m); err != nil {
		return nil, err
	}
	conn, err := connect(ctx, o.AdminURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var tables int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname IN ('parley', 'queuebox') AND c.relkind IN ('r', 'p')`).Scan(&tables); err != nil {
		return nil, err
	}
	if tables > 0 {
		return nil, errors.New("the database is not empty: restore into a new database after deploy/sql/roles.sql, before QueueBox and parley migrate run")
	}
	if err := db.CheckRoles(ctx, conn.QueryRow); err != nil {
		return nil, err
	}
	if err := writeKeys(o); err != nil {
		return nil, err
	}
	// roles.sql made the schemas; the dump makes them again with their grants and the unaccent extension.
	if _, err := conn.Exec(ctx, `DROP SCHEMA IF EXISTS parley CASCADE; DROP SCHEMA IF EXISTS queuebox CASCADE`); err != nil {
		return nil, fmt.Errorf("clear the empty schemas: %w", err)
	}
	o.logf("restoring the database")
	load := exec.CommandContext(ctx, "pg_restore", "--exit-on-error", "--single-transaction", "--dbname="+o.AdminURL,
		filepath.Join(o.Dir, "database.dump"))
	if out, err := load.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("pg_restore: %v: %s", err, strings.TrimSpace(string(out)))
	}
	r := &RestoreResult{Tables: len(m.Tables), Diff: []string{}}
	got := &Manifest{}
	if verify {
		if got.Tables, err = tableStats(ctx, conn); err != nil {
			return nil, err
		}
	}

	o.logf("restoring the object store")
	got.Objects = map[string]string{}
	root := filepath.Join(o.Dir, "objects")
	err = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		key := filepath.ToSlash(rel)
		if err := putFile(ctx, o, key, p); err != nil {
			return err
		}
		r.Objects++
		if verify {
			sum, err := storedSum(ctx, o, key)
			if err != nil {
				return err
			}
			got.Objects[key] = sum
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if verify {
		r.Verified = true
		r.Diff = Diff(m, got)
	}

	d, err := db.Open(ctx, o.AdminURL)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	err = d.AsInstanceReader(ctx, func(ctx context.Context) error {
		res, err := events.Reset(ctx, delivery.Consumer)
		r.Skipped = res.Skipped
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("reset the dispatcher cursors: %w", err)
	}
	if len(r.Diff) > 0 {
		return r, ErrDiffers
	}
	return r, nil
}

func putFile(ctx context.Context, o Options, key, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	ct := mime.TypeByExtension(filepath.Ext(path))
	if ct == "" {
		ct = "application/octet-stream"
	}
	if err := o.Store.Put(ctx, key, f, st.Size(), ct); err != nil {
		return fmt.Errorf("restore object %s: %w", key, err)
	}
	return nil
}

func storedSum(ctx context.Context, o Options, key string) (string, error) {
	r, err := o.Store.Get(ctx, key)
	if err != nil {
		return "", fmt.Errorf("read back object %s: %w", key, err)
	}
	defer func() { _ = r.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// checkKeys refuses a restore whose key files cannot be put in place: the restored data keys and record chains
// open only with the keys of the backup.
func checkKeys(o Options, m *Manifest) error {
	for name, kv := range map[string][2]string{"master_key": {o.Keys.MasterFile, o.Keys.Master}, "anchor_key": {o.Keys.AnchorFile, o.Keys.Anchor}} {
		want, ok := m.Keys[name]
		if !ok {
			continue
		}
		b, err := os.ReadFile(filepath.Join(o.Dir, "keys", name))
		if err != nil {
			return fmt.Errorf("the backup has no keys/%s: put the key files of the backup in its keys folder", name)
		}
		if sha(b) != want {
			return fmt.Errorf("keys/%s is not the key of this backup", name)
		}
		if kv[0] == "" && kv[1] != "" && strings.TrimSpace(kv[1]) != strings.TrimSpace(string(b)) {
			return fmt.Errorf("the configured %s is not the key of the backup: set it to the content of keys/%s", name, name)
		}
	}
	return nil
}

// writeKeys puts the key files of the backup at the configured key file paths.
func writeKeys(o Options) error {
	for name, path := range map[string]string{"master_key": o.Keys.MasterFile, "anchor_key": o.Keys.AnchorFile} {
		if path == "" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(o.Dir, "keys", name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, b) {
			continue
		}
		if err := os.WriteFile(path, b, 0o400); err != nil {
			if errors.Is(err, os.ErrPermission) {
				// A read-only file: replace it.
				if rmErr := os.Remove(path); rmErr == nil {
					err = os.WriteFile(path, b, 0o400)
				}
			}
			if err != nil {
				return fmt.Errorf("write %s to %s: %w; copy keys/%s there by hand before the nodes start", name, path, err, name)
			}
		}
	}
	return nil
}
