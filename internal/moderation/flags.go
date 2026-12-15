// Package moderation holds flags of messages, reports of users, the review queue and the moderator actions (§14).
package moderation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/users"
)

// Target kinds and statuses of flags (§5 flags, reports).
const (
	TargetMessage = "message"
	TargetUser    = "user"

	StatusOpen      = "open"
	StatusDismissed = "dismissed"
	StatusActioned  = "actioned"
)

// MaxReason is the longest reason of a flag or a report.
const MaxReason = 500

// Errors of moderation.
var (
	ErrNotFound       = errors.New("flag not found")
	ErrDecided        = errors.New("the flag is already decided")
	ErrInvalid        = errors.New("invalid moderation request")
	ErrUserNotInScope = errors.New("the user is not a member of this channel")
)

// Flag is a flag of a message or a report of a user. A report is a flag whose target is a user.
type Flag struct {
	ID         uuid.UUID
	TargetKind string
	MessageID  *uuid.UUID
	TargetUser string // the reported user, or the author of the flagged message (a subject ID in a record channel)
	CID        string
	ReporterID ids.UserID // empty for the server, the dashboard or a blocklist
	Reason     string
	Status     string
	Decision   string
	DecidedBy  string
	DecidedAt  *time.Time
	CreatedAt  time.Time
}

const flagCols = `id, target_kind, message_id, coalesce(target_user, ''), coalesce(cid, ''), coalesce(reporter_id, ''), reason,
	status, decision, decided_by, decided_at, created_at`

func scanFlag(row pgx.Row) (*Flag, error) {
	var f Flag
	var reporter string
	if err := row.Scan(&f.ID, &f.TargetKind, &f.MessageID, &f.TargetUser, &f.CID, &reporter, &f.Reason, &f.Status, &f.Decision,
		&f.DecidedBy, &f.DecidedAt, &f.CreatedAt); err != nil {
		return nil, err
	}
	f.ReporterID = ids.UserID(reporter)
	return &f, nil
}

func checkReason(r string) error {
	if utf8.RuneCountInString(r) > MaxReason {
		return fmt.Errorf("%w: reason is at most %d characters", ErrInvalid, MaxReason)
	}
	return nil
}

// FlagMessage files a flag on a message for the review queue and sends flag.new to webhooks and bridges (§14). A
// user flags only a message that they may see, with the flag_message grant; a second open flag of the same user on
// the same message returns the first. A server caller flags as the backend (no reporter).
func FlagMessage(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, c messages.Caller, messageID uuid.UUID, reason string) (*Flag, error) {
	if err := checkReason(reason); err != nil {
		return nil, err
	}
	m, err := messages.Get(ctx, appID, messageID)
	if err != nil {
		return nil, err
	}
	if m.Type == messages.TypeDeleted {
		return nil, messages.ErrNotFound
	}
	ch, err := channels.Get(ctx, appID, ids.CID(m.CID))
	if err != nil {
		return nil, err
	}
	reporter := ids.UserID("")
	if !c.Server {
		if _, err := messages.Authorize(ctx, appID, ch, c, channeltypes.FlagMessage); err != nil {
			if errors.Is(err, channels.ErrNotMember) {
				return nil, messages.ErrNotFound
			}
			return nil, err
		}
		view, err := viewOf(ctx, keys, ch)
		if err != nil {
			return nil, err
		}
		if !messages.InAudience(view, c.UserID, m) {
			return nil, messages.ErrNotFound
		}
		reporter = c.UserID
		prev, err := scanFlag(drel.MustFromContext(ctx).QueryRow(ctx, `SELECT `+flagCols+` FROM flags
			WHERE message_id = $1 AND reporter_id = $2 AND status = 'open'`, messageID, string(reporter)))
		if err == nil {
			return prev, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("load flag: %w", err)
		}
	}
	return insert(ctx, appID, Flag{TargetKind: TargetMessage, MessageID: &messageID, TargetUser: author(m), CID: m.CID,
		ReporterID: reporter, Reason: reason})
}

// AutoFlag files a flag for a message that a blocklist in flag mode matched. It has no reporter.
func AutoFlag(ctx context.Context, appID uuid.UUID, m *messages.Message, list string) error {
	id := m.ID()
	_, err := insert(ctx, appID, Flag{TargetKind: TargetMessage, MessageID: &id, TargetUser: author(m), CID: m.CID,
		Reason: "blocklist:" + list})
	return err
}

// author is how a message names its author: the user ID, or the subject ID in a record channel.
func author(m *messages.Message) string {
	switch {
	case m.UserID != nil:
		return *m.UserID
	case m.SubjectID != nil:
		return *m.SubjectID
	}
	return ""
}

// ReportUser files a report of a user (§14). With a cid, the reporter names a member of that channel as the
// channel shows them: in a policy channel a handle, or a real user ID only of a member the reporter sees at full;
// every other input answers like a non-member (§9.4, SI-20). Without a cid the user must exist in the app.
func ReportUser(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, c messages.Caller, input, cid, reason string) (*Flag, error) {
	if err := checkReason(reason); err != nil {
		return nil, err
	}
	reporter := ids.UserID("")
	if !c.Server {
		reporter = c.UserID
	}
	var target ids.UserID
	if cid != "" {
		ch, err := channels.Get(ctx, appID, ids.CID(cid))
		if err != nil {
			return nil, err
		}
		if !c.Server {
			if _, err := messages.Authorize(ctx, appID, ch, c, channeltypes.FlagMessage); err != nil {
				return nil, err
			}
		}
		view, err := viewOf(ctx, keys, ch)
		if err != nil {
			return nil, err
		}
		u, ok := view.Subject(c.UserID, c.Server, input, disclosure.Alias)
		if !ok {
			return nil, ErrUserNotInScope
		}
		if view == nil || view.Policy == nil {
			if _, err := channels.GetMember(ctx, appID, ch.CID(), u); err != nil {
				if errors.Is(err, channels.ErrNotMember) {
					return nil, ErrUserNotInScope
				}
				return nil, err
			}
		}
		target = u
	} else {
		u, err := ids.ParseUserID(input)
		if err != nil {
			return nil, fmt.Errorf("%w: user_id is not valid", ErrInvalid)
		}
		if _, err := users.Get(ctx, appID, u); err != nil {
			return nil, err
		}
		target = u
	}
	return insert(ctx, appID, Flag{TargetKind: TargetUser, TargetUser: string(target), CID: cid, ReporterID: reporter, Reason: reason})
}

func viewOf(ctx context.Context, keys *apps.Keyring, ch *channels.Channel) (*disclosure.ChannelView, error) {
	if ch.PolicyVersionID == nil {
		return nil, nil
	}
	return channels.View(ctx, keys, ch)
}

// insert writes a flag and its flag.new or report.new event. The event holds the flag ID only. A report without a
// channel is a user event about the reported user.
func insert(ctx context.Context, appID uuid.UUID, f Flag) (*Flag, error) {
	out, err := scanFlag(drel.MustFromContext(ctx).QueryRow(ctx, `
		INSERT INTO flags (app_id, id, target_kind, message_id, target_user, cid, reporter_id, reason)
		VALUES ($1, $2, $3, $4, nullif($5, ''), nullif($6, ''), nullif($7, ''), $8) RETURNING `+flagCols,
		appID, uuid.New(), f.TargetKind, f.MessageID, f.TargetUser, f.CID, string(f.ReporterID), f.Reason))
	if err != nil {
		return nil, fmt.Errorf("save flag: %w", err)
	}
	e := events.Event{AppID: appID, CID: out.CID, Kind: events.FlagNew, Refs: map[string]string{"flag_id": out.ID.String()}}
	if out.TargetKind == TargetUser {
		e.Kind = events.ReportNew
		if out.CID == "" {
			e.UserID = out.TargetUser
		}
	}
	if _, err := events.Append(ctx, e); err != nil {
		return nil, err
	}
	return out, nil
}

// Get returns one flag.
func Get(ctx context.Context, id uuid.UUID) (*Flag, error) {
	f, err := scanFlag(drel.MustFromContext(ctx).QueryRow(ctx, `SELECT `+flagCols+` FROM flags WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load flag: %w", err)
	}
	return f, nil
}

// Filter selects flags for the review queue.
type Filter struct {
	Status     string // empty = every status
	TargetKind string // empty = both
	CID        string
	Before     *time.Time // cursor: flags created before this time
	Limit      int
}

// List returns flags, newest first.
func List(ctx context.Context, f Filter) ([]*Flag, error) {
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 50
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT `+flagCols+` FROM flags
		WHERE ($1 = '' OR status = $1) AND ($2 = '' OR target_kind = $2) AND ($3 = '' OR cid = $3)
		  AND ($4::timestamptz IS NULL OR created_at < $4)
		ORDER BY created_at DESC, id LIMIT $5`, f.Status, f.TargetKind, f.CID, f.Before, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("list flags: %w", err)
	}
	defer rows.Close()
	out := []*Flag{}
	for rows.Next() {
		fl, err := scanFlag(rows)
		if err != nil {
			return nil, fmt.Errorf("list flags: %w", err)
		}
		out = append(out, fl)
	}
	return out, rows.Err()
}

// ForgetUser removes a user from flags and reports when the user is deleted (§16): with a tombstone the user ID
// is replaced, else the rows that name the user as reporter or reported user are deleted.
func ForgetUser(ctx context.Context, user ids.UserID, tombstone ids.UserID) error {
	tx := drel.MustFromContext(ctx)
	if tombstone != "" {
		if _, err := tx.Exec(ctx, `UPDATE flags SET reporter_id = $2 WHERE reporter_id = $1`, string(user), string(tombstone)); err != nil {
			return fmt.Errorf("anonymize flags: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE flags SET target_user = $2 WHERE target_user = $1`, string(user), string(tombstone)); err != nil {
			return fmt.Errorf("anonymize flags: %w", err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM flags WHERE reporter_id = $1 OR target_user = $1`, string(user)); err != nil {
		return fmt.Errorf("delete flags: %w", err)
	}
	return nil
}

func actorUser(actor string) ids.UserID {
	if id, ok := strings.CutPrefix(actor, "user:"); ok {
		return ids.UserID(id)
	}
	return ""
}
