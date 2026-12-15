package moderation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/modrules"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/users"
)

// Moderator actions on a flag (§14).
const (
	ActionDismiss       = "dismiss"
	ActionDeleteMessage = "delete_message"
	ActionBanUser       = "ban_user"
	ActionFreezeChannel = "freeze_channel"
)

// Actions lists the moderator actions on a flag.
var Actions = []string{ActionDismiss, ActionDeleteMessage, ActionBanUser, ActionFreezeChannel}

// BanInput bans a user in one channel (CID) or in the whole app (CID empty).
type BanInput struct {
	UserID    ids.UserID
	CID       string
	Reason    string
	ExpiresAt *time.Time // nil: no end
}

// auditTarget names a user in an audit row: in a record channel by the record subject (§10.1).
func auditTarget(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, ch *channels.Channel, user ids.UserID) (string, error) {
	if ch == nil || !ch.Record {
		return "user:" + string(user), nil
	}
	s, err := records.SubjectOf(ctx, keys, appID, ch.ID().CID, user)
	return "subject:" + s, err
}

// Ban bans a user (§14), sends user.banned and writes an audit row. A channel ban needs a member: it keeps the user
// from writing in the channel and from its events. An app-wide ban keeps the user from writing anywhere in the app
// and closes the user's sockets. A second ban of the same user and scope replaces the first.
func Ban(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, actor string, in BanInput) (*modrules.Ban, error) {
	if err := checkReason(in.Reason); err != nil {
		return nil, err
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(time.Now()) {
		return nil, fmt.Errorf("%w: the ban must end in the future", ErrInvalid)
	}
	var ch *channels.Channel
	if in.CID != "" {
		var err error
		if ch, err = channels.Get(ctx, appID, ids.CID(in.CID)); err != nil {
			return nil, err
		}
		until := channels.BannedForever
		if in.ExpiresAt != nil {
			until = *in.ExpiresAt
		}
		if err := channels.SetBanned(ctx, keys, appID, ch.CID(), in.UserID, &until); err != nil {
			return nil, err
		}
	} else {
		if _, err := users.Get(ctx, appID, in.UserID); err != nil {
			return nil, err
		}
		refs := map[string]string{}
		if in.ExpiresAt != nil {
			refs["expires_at"] = in.ExpiresAt.UTC().Format(time.RFC3339)
		}
		if _, err := events.Append(ctx, events.Event{AppID: appID, UserID: string(in.UserID), Kind: events.UserBanned, Refs: refs}); err != nil {
			return nil, err
		}
	}
	b, err := modrules.SaveBan(ctx, appID, modrules.Ban{UserID: in.UserID, CID: in.CID, Reason: in.Reason, ExpiresAt: in.ExpiresAt, CreatedBy: actor})
	if err != nil {
		return nil, err
	}
	target, err := auditTarget(ctx, keys, appID, ch, in.UserID)
	if err != nil {
		return nil, err
	}
	details := map[string]any{"cid": in.CID, "reason": in.Reason}
	if in.ExpiresAt != nil {
		details["expires_at"] = in.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return b, audit.App(ctx, appID, actor, "user.banned", target, details)
}

// Unban lifts the ban of a user in a scope, sends user.unbanned and writes an audit row.
func Unban(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, actor string, user ids.UserID, cid string) error {
	if _, err := modrules.DeleteBan(ctx, user, cid); err != nil {
		return err
	}
	var ch *channels.Channel
	if cid != "" {
		var err error
		if ch, err = channels.Get(ctx, appID, ids.CID(cid)); err != nil {
			return err
		}
		if err := channels.SetBanned(ctx, keys, appID, ch.CID(), user, nil); err != nil && !errors.Is(err, channels.ErrNotMember) {
			return err
		}
	} else if _, err := events.Append(ctx, events.Event{AppID: appID, UserID: string(user), Kind: events.UserUnbanned}); err != nil {
		return err
	}
	target, err := auditTarget(ctx, keys, appID, ch, user)
	if err != nil {
		return err
	}
	return audit.App(ctx, appID, actor, "user.unbanned", target, map[string]any{"cid": cid})
}

// Decision is a moderator's answer to a flag.
type Decision struct {
	Action string
	// BanScope is channel or app for ban_user; the default is channel when the flag has a channel.
	BanScope   string
	BanSeconds int // 0: no end
	Reason     string
}

// Decide applies a moderator action to an open flag (§14): dismiss it, delete the flagged message, ban the user
// that it names, or freeze its channel. Each action writes an audit row and its event; the flag becomes dismissed
// or actioned. Deleting a message also closes the other open flags of that message.
func Decide(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, actor string, id uuid.UUID, d Decision) (*Flag, error) {
	f, err := Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if f.Status != StatusOpen {
		return nil, fmt.Errorf("%w: its status is %s", ErrDecided, f.Status)
	}
	if !slices.Contains(Actions, d.Action) {
		return nil, fmt.Errorf("%w: action must be dismiss, delete_message, ban_user or freeze_channel", ErrInvalid)
	}
	if err := checkReason(d.Reason); err != nil {
		return nil, err
	}
	status, closeMessage := StatusActioned, false
	details := map[string]any{"flag_id": f.ID.String(), "action": d.Action}
	switch d.Action {
	case ActionDismiss:
		status = StatusDismissed
	case ActionDeleteMessage:
		if f.MessageID == nil {
			return nil, fmt.Errorf("%w: a report of a user has no message to delete", ErrInvalid)
		}
		if _, err := messages.Delete(ctx, keys, appID, messages.Caller{Server: true}, *f.MessageID, false); err != nil {
			return nil, err
		}
		closeMessage = true
	case ActionBanUser:
		user, err := flaggedUser(ctx, appID, f)
		if err != nil {
			return nil, err
		}
		in := BanInput{UserID: user, Reason: d.Reason}
		switch d.BanScope {
		case "", "channel":
			in.CID = f.CID
		case "app":
		default:
			return nil, fmt.Errorf("%w: ban_scope must be channel or app", ErrInvalid)
		}
		if d.BanSeconds < 0 {
			return nil, fmt.Errorf("%w: ban_seconds cannot be negative", ErrInvalid)
		}
		if d.BanSeconds > 0 {
			t := time.Now().Add(time.Duration(d.BanSeconds) * time.Second).UTC()
			in.ExpiresAt = &t
		}
		if _, err := Ban(ctx, keys, appID, actor, in); err != nil {
			return nil, err
		}
		details["scope"] = map[bool]string{true: "channel", false: "app"}[in.CID != ""]
	case ActionFreezeChannel:
		if f.CID == "" {
			return nil, fmt.Errorf("%w: the flag names no channel", ErrInvalid)
		}
		frozen := true
		if _, err := channels.Update(ctx, keys, appID, ids.CID(f.CID), channels.Patch{Frozen: &frozen}, actorUser(actor)); err != nil {
			return nil, err
		}
	}
	tx := drel.MustFromContext(ctx)
	if closeMessage {
		if _, err := tx.Exec(ctx, `UPDATE flags SET status = $2, decision = $3, decided_by = $4, decided_at = now()
			WHERE message_id = $1 AND status = 'open'`, *f.MessageID, status, d.Action, actor); err != nil {
			return nil, fmt.Errorf("decide flags: %w", err)
		}
	} else if _, err := tx.Exec(ctx, `UPDATE flags SET status = $2, decision = $3, decided_by = $4, decided_at = now() WHERE id = $1`,
		f.ID, status, d.Action, actor); err != nil {
		return nil, fmt.Errorf("decide flag: %w", err)
	}
	if err := audit.App(ctx, appID, actor, "moderation."+d.Action, "flag:"+f.ID.String(), details); err != nil {
		return nil, err
	}
	return Get(ctx, id)
}

// flaggedUser is the user that a flag names: the reported user, or the author of the flagged message.
func flaggedUser(ctx context.Context, appID uuid.UUID, f *Flag) (ids.UserID, error) {
	if f.TargetUser == "" {
		return "", fmt.Errorf("%w: the flagged message has no author to ban", ErrInvalid)
	}
	if f.TargetKind == TargetMessage && f.CID != "" {
		ch, err := channels.Get(ctx, appID, ids.CID(f.CID))
		if err != nil {
			return "", err
		}
		if ch.Record {
			m, err := records.Users(ctx, appID, f.CID, []string{f.TargetUser})
			if err != nil {
				return "", err
			}
			if m[f.TargetUser] == "" {
				return "", fmt.Errorf("%w: the author is erased", ErrInvalid)
			}
			return m[f.TargetUser], nil
		}
	}
	return ids.UserID(f.TargetUser), nil
}
