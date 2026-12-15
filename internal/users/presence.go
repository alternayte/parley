package users

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
)

// Presence timings (§5 nodes, §8.2).
const (
	NodeHeartbeatS = 5
	NodeDeadS      = 15
)

// liveUser is true when a presence row of a live node exists for ($1 app, $2 user).
const liveUser = `EXISTS (SELECT 1 FROM presence p JOIN nodes n ON n.id = p.node_id
	WHERE p.app_id = $1 AND p.user_id = $2 AND p.sockets > 0 AND n.heartbeat_at > now() - interval '15 seconds')`

// NodeHeartbeat records that a node is alive. It runs in an instance transaction.
func NodeHeartbeat(ctx context.Context, node uuid.UUID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO nodes (id) VALUES ($1)
		ON CONFLICT (id) DO UPDATE SET heartbeat_at = now()`, node); err != nil {
		return fmt.Errorf("node heartbeat: %w", err)
	}
	return nil
}

// RemoveNode deletes a node row. Its presence rows go through ReapUser.
func RemoveNode(ctx context.Context, node uuid.UUID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM nodes WHERE id = $1`, node); err != nil {
		return fmt.Errorf("remove node: %w", err)
	}
	return nil
}

// Stale is a presence row of a node that is dead or gone.
type Stale struct {
	AppID  uuid.UUID
	UserID ids.UserID
	NodeID uuid.UUID
}

// StalePresence lists at most limit presence rows of nodes without a heartbeat in the last 15 s, or of one node.
// It runs in an instance transaction.
func StalePresence(ctx context.Context, node *uuid.UUID, limit int) ([]Stale, error) {
	q := `SELECT p.app_id, p.user_id, p.node_id FROM presence p LEFT JOIN nodes n ON n.id = p.node_id
		WHERE n.id IS NULL OR n.heartbeat_at <= now() - interval '15 seconds' LIMIT $1`
	args := []any{limit}
	if node != nil {
		q = `SELECT app_id, user_id, node_id FROM presence WHERE node_id = $2 LIMIT $1`
		args = append(args, *node)
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("stale presence: %w", err)
	}
	defer rows.Close()
	var out []Stale
	for rows.Next() {
		var s Stale
		var u string
		if err := rows.Scan(&s.AppID, &u, &s.NodeID); err != nil {
			return nil, fmt.Errorf("stale presence: %w", err)
		}
		s.UserID = ids.UserID(u)
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeleteDeadNodes removes node rows without a heartbeat for an hour. Their presence rows are reaped first.
func DeleteDeadNodes(ctx context.Context) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM nodes n WHERE n.heartbeat_at < now() - interval '1 hour'
		AND NOT EXISTS (SELECT 1 FROM presence p WHERE p.node_id = n.id)`); err != nil {
		return fmt.Errorf("delete dead nodes: %w", err)
	}
	return nil
}

// SetSockets writes the number of sockets that a node holds for a user, and appends user.presence.changed when the
// user goes online or offline across all live nodes (§7.5). An invisible user never makes the event.
// It runs in the app transaction of ctx.
func SetSockets(ctx context.Context, appID uuid.UUID, user ids.UserID, node uuid.UUID, sockets int) error {
	tx := drel.MustFromContext(ctx)
	var invisible bool
	// The row lock orders the presence changes of one user across nodes.
	err := tx.QueryRow(ctx, `SELECT invisible FROM users WHERE app_id = $1 AND id = $2 FOR UPDATE`, appID, string(user)).Scan(&invisible)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // the user is gone; nothing to show
	}
	if err != nil {
		return fmt.Errorf("presence: %w", err)
	}
	var was bool
	if err := tx.QueryRow(ctx, `SELECT `+liveUser, appID, string(user)).Scan(&was); err != nil {
		return fmt.Errorf("presence: %w", err)
	}
	if sockets > 0 {
		_, err = tx.Exec(ctx, `INSERT INTO presence (app_id, user_id, node_id, sockets) VALUES ($1, $2, $3, $4)
			ON CONFLICT (app_id, user_id, node_id) DO UPDATE SET sockets = EXCLUDED.sockets, updated_at = now()`,
			appID, string(user), node, sockets)
	} else {
		_, err = tx.Exec(ctx, `DELETE FROM presence WHERE app_id = $1 AND user_id = $2 AND node_id = $3`, appID, string(user), node)
	}
	if err != nil {
		return fmt.Errorf("presence: %w", err)
	}
	if err := Touch(ctx, appID, user); err != nil {
		return err
	}
	var now bool
	if err := tx.QueryRow(ctx, `SELECT `+liveUser, appID, string(user)).Scan(&now); err != nil {
		return fmt.Errorf("presence: %w", err)
	}
	if was == now || invisible {
		return nil
	}
	return appendPresence(ctx, appID, user, now)
}

func appendPresence(ctx context.Context, appID uuid.UUID, user ids.UserID, online bool) error {
	v := "false"
	if online {
		v = "true"
	}
	_, err := events.Append(ctx, events.Event{AppID: appID, UserID: string(user), Kind: events.UserPresenceChanged,
		Refs: map[string]string{"online": v}})
	return err
}

// ReapUser deletes one stale presence row and appends user.presence.changed offline when the user has no other
// live socket. It runs in the app transaction of ctx.
func ReapUser(ctx context.Context, s Stale) error {
	return SetSockets(ctx, s.AppID, s.UserID, s.NodeID, 0)
}

// LiveFor is how long a node reuses its answer to "has this user a live socket". Rendering asks it for every person
// in every message, on every node; presence changes with heartbeats of several seconds anyway.
const LiveFor = time.Second

type liveKey struct {
	app  uuid.UUID
	user ids.UserID
}

type liveEntry struct {
	live bool
	at   time.Time
}

var liveCache sync.Map // liveKey → liveEntry

// Live returns the users among list that have a live socket on a node with a fresh heartbeat. It does not apply
// invisibility: a caller that shows presence to others must treat an invisible user as offline, from a user row it
// read now. An answer is reused for LiveFor.
func Live(ctx context.Context, appID uuid.UUID, list []ids.UserID) (map[ids.UserID]bool, error) {
	out := map[ids.UserID]bool{}
	now := time.Now()
	var ask []ids.UserID
	for _, u := range list {
		if v, ok := liveCache.Load(liveKey{appID, u}); ok && now.Sub(v.(liveEntry).at) < LiveFor {
			if v.(liveEntry).live {
				out[u] = true
			}
			continue
		}
		ask = append(ask, u)
	}
	if len(ask) == 0 {
		return out, nil
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT DISTINCT p.user_id FROM presence p
		JOIN nodes n ON n.id = p.node_id AND n.heartbeat_at > now() - interval '15 seconds'
		WHERE p.app_id = $1 AND p.user_id = ANY($2) AND p.sockets > 0`, appID, rawIDs(ask))
	if err != nil {
		return nil, fmt.Errorf("online users: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, fmt.Errorf("online users: %w", err)
		}
		out[ids.UserID(u)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if liveCount.Add(int64(len(ask))) > liveSweep {
		liveCount.Store(0)
		liveCache.Range(func(k, v any) bool {
			if now.Sub(v.(liveEntry).at) >= LiveFor {
				liveCache.Delete(k)
			}
			return true
		})
	}
	for _, u := range ask {
		liveCache.Store(liveKey{appID, u}, liveEntry{live: out[u], at: now})
	}
	return out, nil
}

// ForgetLive drops the reused answer for a user. Every node's hub calls it for each presence event before it sends
// the event, so a client that got the event reads the new presence in its next request.
func ForgetLive(appID uuid.UUID, user ids.UserID) { liveCache.Delete(liveKey{appID, user}) }

// The cache is swept after every liveSweep stores, so it holds about the users asked for in the last second.
const liveSweep = 50000

var liveCount atomic.Int64

// presenceOnVisibility appends a presence change when an online user turns invisible (offline for others) or visible again.
// It runs after the user row changed, in the same transaction.
func presenceOnVisibility(ctx context.Context, appID uuid.UUID, user ids.UserID, invisible bool) error {
	var live bool
	if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT `+liveUser, appID, string(user)).Scan(&live); err != nil {
		return fmt.Errorf("presence: %w", err)
	}
	if !live {
		return nil
	}
	return appendPresence(ctx, appID, user, !invisible)
}

// Connected returns the users among list who have an open socket on a live node, invisible users included: they
// read messages as they arrive, so they get no push (§13.2).
func Connected(ctx context.Context, appID uuid.UUID, list []ids.UserID) (map[ids.UserID]bool, error) {
	out := map[ids.UserID]bool{}
	if len(list) == 0 {
		return out, nil
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT DISTINCT p.user_id FROM presence p
		JOIN nodes n ON n.id = p.node_id AND n.heartbeat_at > now() - interval '15 seconds'
		WHERE p.app_id = $1 AND p.user_id = ANY($2) AND p.sockets > 0`, appID, rawIDs(list))
	if err != nil {
		return nil, fmt.Errorf("connected users: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, fmt.Errorf("connected users: %w", err)
		}
		out[ids.UserID(u)] = true
	}
	return out, rows.Err()
}

// MarkActive records that a user was active in the month of at (§5 user_activity). It reports whether this is the
// user's first activity in that month. The caller keeps a cache, so this runs about once per user per month per node.
func MarkActive(ctx context.Context, appID uuid.UUID, user ids.UserID, at time.Time) (bool, error) {
	at = at.UTC()
	month := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)
	n, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO user_activity (app_id, user_id, month, first_at)
		VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, appID, string(user), month, at)
	if err != nil {
		return false, fmt.Errorf("mark activity: %w", err)
	}
	return n > 0, nil
}

// NewActive counts the users whose first activity of the month falls on day (UTC).
func NewActive(ctx context.Context, appID uuid.UUID, day time.Time) (int, error) {
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	var n int
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM user_activity
		WHERE app_id = $1 AND month = date_trunc('month', $2::timestamptz AT TIME ZONE 'UTC')::date
		  AND first_at >= $2 AND first_at < $2 + interval '1 day'`, appID, start).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count active users: %w", err)
	}
	return n, nil
}

// MonthActive counts the users of an app who were active in the UTC month of at.
func MonthActive(ctx context.Context, appID uuid.UUID, at time.Time) (int, error) {
	at = at.UTC()
	month := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)
	var n int
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM user_activity WHERE app_id = $1 AND month = $2`,
		appID, month).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count monthly active users: %w", err)
	}
	return n, nil
}

// LiveNodes counts the nodes with a heartbeat in the last 15 seconds.
func LiveNodes(ctx context.Context) (int, error) {
	var n int
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM nodes WHERE heartbeat_at > now() - interval '15 seconds'`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count nodes: %w", err)
	}
	return n, nil
}

// Connections counts the open sockets of an app on live nodes.
func Connections(ctx context.Context, appID uuid.UUID) (int, error) {
	var n int
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT coalesce(sum(p.sockets), 0) FROM presence p JOIN nodes n ON n.id = p.node_id
		WHERE p.app_id = $1 AND n.heartbeat_at > now() - interval '15 seconds'`, appID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count connections: %w", err)
	}
	return n, nil
}
