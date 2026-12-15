// Package audit appends to the audit log (§5 audit_log). The runtime role can only insert and read rows (SI-16).
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

// Entry is one audit row. AppID is nil for an instance row. Actor is "<kind>:<id>" (for example "server",
// "user:ana", "dashboard:admin@example.com"); the part before the first colon is the actor kind.
type Entry struct {
	AppID   *uuid.UUID
	Actor   string
	Action  string
	Target  string
	Details map[string]any
}

// Write appends an entry in the transaction of ctx. The audit row commits or rolls back with the change.
func Write(ctx context.Context, e Entry) error {
	kind, id, _ := strings.Cut(e.Actor, ":")
	if kind == "" {
		kind = "system"
	}
	details := e.Details
	if details == nil {
		details = map[string]any{}
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("encode audit details: %w", err)
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO audit_log (app_id, actor_kind, actor_id, action, target, details)
		VALUES ($1, $2, $3, $4, $5, $6)`, e.AppID, kind, id, e.Action, e.Target, raw); err != nil {
		return fmt.Errorf("write audit row: %w", err)
	}
	return nil
}

// App is a shortcut for an entry of one app.
func App(ctx context.Context, appID uuid.UUID, actor, action, target string, details map[string]any) error {
	return Write(ctx, Entry{AppID: &appID, Actor: actor, Action: action, Target: target, Details: details})
}

// AuditRow is a stored audit row.
type AuditRow struct {
	ID        int64           `json:"id"`
	At        time.Time       `json:"at"`
	ActorKind string          `json:"actor_kind"`
	ActorID   string          `json:"actor_id"`
	Action    string          `json:"action"`
	Target    string          `json:"target"`
	Details   json.RawMessage `json:"details" parley:"opaque"`
}

// Filter selects audit rows.
type Filter struct {
	Action string // an action, or a prefix that ends with "." (for example "moderation.")
	Target string
	Actor  string // an actor kind ("dashboard") or kind and ID ("dashboard:admin@acme.test")
	From   *time.Time
	To     *time.Time
	Before int64 // an ID cursor; 0 = newest
	Limit  int
}

// List returns the audit rows of the app of the transaction (or the instance rows in an instance transaction),
// newest first.
func List(ctx context.Context, f Filter) ([]AuditRow, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	kind, id, _ := strings.Cut(f.Actor, ":")
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT id, at, actor_kind, actor_id, action, target, details FROM audit_log
		WHERE ($1 = '' OR action = $1 OR (right($1, 1) = '.' AND starts_with(action, $1))) AND ($2 = '' OR target = $2)
		  AND ($3 = '' OR actor_kind = $3) AND ($4 = '' OR actor_id = $4)
		  AND ($5::timestamptz IS NULL OR at >= $5) AND ($6::timestamptz IS NULL OR at < $6) AND ($7 = 0 OR id < $7)
		ORDER BY id DESC LIMIT $8`, f.Action, f.Target, kind, id, f.From, f.To, f.Before, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("list audit rows: %w", err)
	}
	defer rows.Close()
	out := []AuditRow{}
	for rows.Next() {
		var r AuditRow
		if err := rows.Scan(&r.ID, &r.At, &r.ActorKind, &r.ActorID, &r.Action, &r.Target, &r.Details); err != nil {
			return nil, fmt.Errorf("list audit rows: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Purge deletes the audit rows of the app of the transaction that are older than before, and returns their count.
// Only the owner role may delete audit rows (SI-16): `parley audit purge` runs it on the owner connection.
func Purge(ctx context.Context, before time.Time) (int64, error) {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM audit_log WHERE at < $1`, before)
	if err != nil {
		return 0, fmt.Errorf("purge audit rows: %w", err)
	}
	return n, nil
}
