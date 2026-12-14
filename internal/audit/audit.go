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

// Row is a stored audit row.
type Row struct {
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
	Action string
	Target string
	Before int64 // an ID cursor; 0 = newest
	Limit  int
}

// List returns the audit rows of the app of the transaction, newest first.
func List(ctx context.Context, f Filter) ([]Row, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT id, at, actor_kind, actor_id, action, target, details FROM audit_log
		WHERE ($1 = '' OR action = $1) AND ($2 = '' OR target = $2) AND ($3 = 0 OR id < $3)
		ORDER BY id DESC LIMIT $4`, f.Action, f.Target, f.Before, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("list audit rows: %w", err)
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.ID, &r.At, &r.ActorKind, &r.ActorID, &r.Action, &r.Target, &r.Details); err != nil {
			return nil, fmt.Errorf("list audit rows: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
