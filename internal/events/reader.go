package events

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Cursor is a D-21 snapshot cursor. Rows committed after Prev and visible in Cur form the open range;
// After is the last row ID already read from that range. An empty Cur means no open range.
type Cursor struct {
	Prev  string
	Cur   string
	After int64
	At    int64 // unix seconds when Prev was taken
	curAt int64
}

// ErrBadCursor is returned for a cursor that does not decode.
var ErrBadCursor = errors.New("invalid cursor")

// Encode returns an opaque text form of the cursor.
func (c Cursor) Encode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.Prev + "|" + c.Cur + "|" + strconv.FormatInt(c.After, 10) + "|" + strconv.FormatInt(c.At, 10)))
}

// DecodeCursor parses a cursor made by Encode.
func DecodeCursor(s string) (Cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, ErrBadCursor
	}
	parts := strings.Split(string(b), "|")
	if len(parts) != 4 || !validSnapshot(parts[0]) || (parts[1] != "" && !validSnapshot(parts[1])) {
		return Cursor{}, ErrBadCursor
	}
	after, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || after < 0 {
		return Cursor{}, ErrBadCursor
	}
	at, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return Cursor{}, ErrBadCursor
	}
	return Cursor{Prev: parts[0], Cur: parts[1], After: after, At: at}, nil
}

// validSnapshot checks the text form "xmin:xmax:xip,xip".
func validSnapshot(s string) bool {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return false
	}
	for i, p := range parts {
		if i == 2 && p == "" {
			continue
		}
		for _, n := range strings.Split(p, ",") {
			if _, err := strconv.ParseUint(n, 10, 64); err != nil {
				return false
			}
		}
	}
	return true
}

// Xmin returns the xmin of the cursor's oldest snapshot.
func (c Cursor) Xmin() uint64 {
	v, _ := strconv.ParseUint(strings.SplitN(c.Prev, ":", 2)[0], 10, 64)
	return v
}

// Xmax returns the xmax of the cursor's newest snapshot.
func (c Cursor) Xmax() uint64 {
	s := c.Cur
	if s == "" {
		s = c.Prev
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 {
		return 0
	}
	v, _ := strconv.ParseUint(parts[1], 10, 64)
	return v
}

// Now returns a cursor at the current snapshot: it reads only rows that commit later.
func Now(ctx context.Context) (Cursor, error) {
	var snap string
	if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT pg_current_snapshot()::text`).Scan(&snap); err != nil {
		return Cursor{}, fmt.Errorf("current snapshot: %w", err)
	}
	return Cursor{Prev: snap, At: time.Now().Unix()}, nil
}

// Filter limits a read. Empty fields do not filter.
type Filter struct {
	Partition int // dispatch partition; -1 = all
	AppID     uuid.UUID
	CIDs      []string
	UserID    string // with CIDs: also the user's own events
}

// Read returns up to limit rows after c, ordered by ID, and the next cursor.
// Run it in a REPEATABLE READ transaction so that the snapshot and the rows agree.
func Read(ctx context.Context, c Cursor, f Filter, limit int) ([]Row, Cursor, error) {
	tx := drel.MustFromContext(ctx)
	if c.Prev == "" {
		return nil, c, ErrBadCursor
	}
	if c.Cur == "" {
		if err := tx.QueryRow(ctx, `SELECT pg_current_snapshot()::text`).Scan(&c.Cur); err != nil {
			return nil, c, fmt.Errorf("current snapshot: %w", err)
		}
		c.After = 0
		c.curAt = time.Now().Unix()
	}
	where := []string{
		`pg_visible_in_snapshot(xid, $2::pg_snapshot)`,
		`NOT pg_visible_in_snapshot(xid, $1::pg_snapshot)`,
		`id > $3`,
	}
	// The two visibility tests decide the range; the xid bound only lets an index find it. The first page of a range
	// reads by xid. A later page of a partition-wide read seeks by ID after the last row read: the rows of the range
	// up to After are all read (ORDER BY id), and reading by xid again would scan the whole range for every page, so
	// a reader far behind (after a bulk import) would catch up in quadratic time.
	if c.After == 0 || f.CIDs != nil {
		where = append(where, `xid >= pg_snapshot_xmin($1::pg_snapshot)`)
	}
	args := []any{c.Prev, c.Cur, c.After}
	if f.Partition >= 0 {
		args = append(args, f.Partition)
		where = append(where, fmt.Sprintf("dispatch_partition = $%d", len(args)))
	}
	if f.AppID != uuid.Nil {
		args = append(args, f.AppID)
		where = append(where, fmt.Sprintf("app_id = $%d", len(args)))
	}
	const cols = `SELECT id, app_id, coalesce(cid, '') AS cid, coalesce(user_id, '') AS user_id, coalesce(seq, 0) AS seq,
	             kind, refs, audience, coalesce(members_version, 0) AS members_version, dispatch_partition, created_at,
	             coalesce(trace, '') AS trace FROM event_log WHERE `
	var q string
	switch {
	case f.CIDs != nil && f.UserID != "":
		// The channels' events and the user's own events, each read through its own index with equality on its
		// leading columns. One OR of both let the planner pick an index on the app and the range alone when its
		// statistics did not cover the range yet; a reconnect burst then read every event of the app per sync.
		args = append(args, f.CIDs, f.UserID, limit)
		nc, nu, nl := len(args)-2, len(args)-1, len(args)
		base := strings.Join(where, " AND ")
		q = fmt.Sprintf(`(%s%s AND cid = ANY($%d) ORDER BY id LIMIT $%d) UNION ALL
			(%s%s AND cid IS NULL AND user_id = $%d ORDER BY id LIMIT $%d) ORDER BY id LIMIT $%d`,
			cols, base, nc, nl, cols, base, nu, nl, nl)
	default:
		if f.CIDs != nil {
			args = append(args, f.CIDs)
			where = append(where, fmt.Sprintf("cid = ANY($%d)", len(args)))
		}
		args = append(args, limit)
		q = cols + strings.Join(where, " AND ") + fmt.Sprintf(` ORDER BY id LIMIT $%d`, len(args))
	}
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, c, fmt.Errorf("read events: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		var appID *uuid.UUID
		var kind string
		if err := rows.Scan(&r.ID, &appID, &r.CID, &r.UserID, &r.Seq, &kind, &r.Refs, &r.Audience,
			&r.MembersVersion, &r.Partition, &r.CreatedAt, &r.Trace); err != nil {
			return nil, c, fmt.Errorf("scan event: %w", err)
		}
		if appID != nil {
			r.AppID = *appID
		}
		r.Kind = Kind(kind)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, c, fmt.Errorf("read events: %w", err)
	}
	next := c
	if len(out) < limit {
		at := c.curAt
		if at == 0 {
			at = time.Now().Unix()
		}
		next = Cursor{Prev: c.Cur, At: at}
	} else {
		next.After = out[len(out)-1].ID
	}
	return out, next, nil
}

// ErrNotFound means the event no longer exists: its daily partition is dropped (D-21).
var ErrNotFound = errors.New("event not found")

// Get returns one event by ID, in the app transaction of ctx.
func Get(ctx context.Context, id int64) (Row, error) {
	var r Row
	var appID *uuid.UUID
	var kind string
	err := drel.MustFromContext(ctx).QueryRow(ctx, `
		SELECT id, app_id, coalesce(cid, ''), coalesce(user_id, ''), coalesce(seq, 0), kind, refs, audience,
		       coalesce(members_version, 0), dispatch_partition, created_at
		FROM event_log WHERE id = $1`, id).Scan(&r.ID, &appID, &r.CID, &r.UserID, &r.Seq, &kind, &r.Refs, &r.Audience,
		&r.MembersVersion, &r.Partition, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, ErrNotFound
	}
	if err != nil {
		return Row{}, fmt.Errorf("load event %d: %w", id, err)
	}
	if appID != nil {
		r.AppID = *appID
	}
	r.Kind = Kind(kind)
	return r, nil
}
