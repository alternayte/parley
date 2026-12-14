package privacy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
)

// AppGrace is how long a deleted app keeps its data before the shred (§16).
const AppGrace = 30 * 24 * time.Hour

// kept are the app tables that the shred never changes: their rows stay, unreadable without keys, until
// `parley audit purge` (SI-16). data_keys goes last, on its own.
var kept = map[string]bool{"audit_log": true, "record_log": true, "data_keys": true}

// DueApps lists the deleted apps whose grace ended at now and that are not shredded yet.
func DueApps(ctx context.Context, now time.Time) ([]uuid.UUID, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT id FROM apps WHERE status = $1 AND deleted_at < $2 ORDER BY deleted_at`,
		apps.StatusDeleted, now.Add(-AppGrace))
	if err != nil {
		return nil, fmt.Errorf("list deleted apps: %w", err)
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ShredApp deletes the rows of a deleted app in chunks of 1,000 per transaction, the objects of its uploads and
// exports, every content key and finally the data key (§16). audit_log and record_log rows stay. A table that a
// foreign key still holds waits for the next pass.
func ShredApp(ctx context.Context, inTx InTx, keys *apps.Keyring, appID uuid.UUID, dropObject func(context.Context, string) error) error {
	for _, q := range []string{
		`SELECT object_key FROM uploads WHERE app_id = $1 LIMIT 1000`,
		`SELECT object_key FROM exports WHERE app_id = $1 AND object_key <> '' LIMIT 1000`,
	} {
		for {
			var objects []string
			if err := inTx(ctx, func(ctx context.Context) error {
				var err error
				objects, err = objectsOf(ctx, q, appID)
				if err != nil || len(objects) == 0 {
					return err
				}
				for _, k := range objects {
					if err := dropObject(ctx, k); err != nil {
						return err
					}
				}
				_, err = drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM uploads WHERE app_id = $1 AND object_key = ANY($2)`, appID, objects)
				if err == nil {
					_, err = drel.MustFromContext(ctx).Exec(ctx, `UPDATE exports SET object_key = '' WHERE app_id = $1 AND object_key = ANY($2)`, appID, objects)
				}
				return err
			}); err != nil {
				return err
			}
			if len(objects) < 1000 {
				break
			}
		}
	}
	var tables []string
	if err := inTx(ctx, func(ctx context.Context) error {
		var err error
		tables, err = appTables(ctx)
		return err
	}); err != nil {
		return err
	}
	for pass := 0; len(tables) > 0; pass++ {
		var waiting []string
		for _, t := range tables {
			held, err := shredTable(ctx, inTx, appID, t)
			if err != nil {
				return err
			}
			if held {
				waiting = append(waiting, t)
			}
		}
		if len(waiting) == len(tables) {
			return fmt.Errorf("shred app: foreign keys hold rows in %v", waiting)
		}
		tables = waiting
	}
	err := inTx(ctx, func(ctx context.Context) error {
		if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM data_keys WHERE app_id = $1`, appID); err != nil {
			return fmt.Errorf("delete data key: %w", err)
		}
		if err := apps.MarkShredded(ctx, appID); err != nil {
			return err
		}
		return audit.App(ctx, appID, "system", "app.shredded", "app:"+appID.String(), nil)
	})
	keys.Forget(appID)
	return err
}

// appTables lists the tables with an app_id column that the server role may delete from, except the kept ones.
func appTables(ctx context.Context) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT c.table_name FROM information_schema.columns c
		JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
		WHERE c.table_schema = current_schema() AND c.column_name = 'app_id'
			AND NOT EXISTS (SELECT 1 FROM pg_inherits i WHERE i.inhrelid = format('%I.%I', c.table_schema, c.table_name)::regclass)
			AND has_table_privilege(format('%I.%I', c.table_schema, c.table_name), 'DELETE')
		ORDER BY c.table_name`)
	if err != nil {
		return nil, fmt.Errorf("list app tables: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		if !kept[t] {
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

// shredTable deletes the app's rows of one table, 1,000 per transaction. It reports held when a foreign key refuses.
func shredTable(ctx context.Context, inTx InTx, appID uuid.UUID, table string) (bool, error) {
	q := fmt.Sprintf(`DELETE FROM %[1]s WHERE (tableoid, ctid) IN (SELECT tableoid, ctid FROM %[1]s WHERE app_id = $1 LIMIT 1000)`,
		pgxIdent(table))
	for {
		var n int64
		err := inTx(ctx, func(ctx context.Context) error {
			tag, err := drel.MustFromContext(ctx).Exec(ctx, q, appID)
			n = tag
			return err
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("shred %s: %w", table, err)
		}
		if n < 1000 {
			return false, nil
		}
	}
}

func pgxIdent(s string) string { return `"` + s + `"` }

func objectsOf(ctx context.Context, q string, appID uuid.UUID) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, q, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}
