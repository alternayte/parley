package privacy

import (
	"context"
	"crypto/ed25519"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/users"
)

// Reason is why a legal hold is set or released. The code is plain; the text is encrypted in record channels.
type Reason struct {
	Code string
	Text string
}

// holdRow appends legal_hold_set or legal_hold_released in a record channel and signs the new head (§10.3, §10.4).
func holdRow(ctx context.Context, keys *apps.Keyring, anchor ed25519.PrivateKey, appID uuid.UUID, cid, actor, target string,
	on bool, r Reason) error {
	kind := records.LegalHoldSet
	if !on {
		kind = records.LegalHoldReleased
	}
	subject := records.System
	if id, ok := strings.CutPrefix(actor, "user:"); ok {
		var err error
		if subject, err = records.SubjectOf(ctx, keys, appID, cid, ids.UserID(id)); err != nil {
			return err
		}
	}
	row := records.Row{Kind: kind, Subject: subject, Target: target, Data: map[string]any{"reason_code": r.Code}}
	if r.Text != "" {
		row.Content = records.Content{Text: r.Text}
	}
	if _, err := records.Append(ctx, keys, appID, cid, row); err != nil {
		return err
	}
	_, err := records.AnchorHead(ctx, appID, cid, anchor)
	return err
}

// SetChannelHold sets (on) or releases a legal hold on a channel in the transaction of ctx. It reports whether the
// flag changed. After a release the caller runs the erasures that waited for the channel (Process).
func SetChannelHold(ctx context.Context, keys *apps.Keyring, anchor ed25519.PrivateKey, appID uuid.UUID, cid ids.CID, actor string,
	on bool, r Reason) (bool, error) {
	ch, changed, err := channels.SetLegalHold(ctx, appID, cid, on)
	if err != nil || !changed {
		return false, err
	}
	details := map[string]any{"held": on, "reason_code": r.Code}
	if ch.Record {
		if err := holdRow(ctx, keys, anchor, appID, string(cid), actor, "", on, r); err != nil {
			return false, err
		}
		if id, ok := strings.CutPrefix(actor, "user:"); ok {
			sub, err := records.SubjectOf(ctx, keys, appID, string(cid), ids.UserID(id))
			if err != nil {
				return false, err
			}
			actor = "user:" + sub
		}
	} else {
		details["reason"] = r.Text
	}
	action := "channel.legal_hold_set"
	if !on {
		action = "channel.legal_hold_released"
	}
	// Webhooks and bridges learn of the change; members do not (D-158).
	if _, err := events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: events.ChannelLegalHoldChanged,
		Refs: map[string]string{"held": strconv.FormatBool(on)}, MembersVersion: ch.MembersVersion}); err != nil {
		return false, err
	}
	return true, audit.App(ctx, appID, actor, action, string(cid), details)
}

// SetUserHold sets (on) or releases a legal hold on a user, and appends a hold row for the user's subject in each
// record channel. It reports whether the flag changed.
func SetUserHold(ctx context.Context, keys *apps.Keyring, anchor ed25519.PrivateKey, appID uuid.UUID, user ids.UserID, actor string,
	on bool, r Reason) (bool, error) {
	changed, err := users.SetLegalHold(ctx, appID, user, on)
	if err != nil || !changed {
		return false, err
	}
	subjects, err := records.SubjectsOfUser(ctx, appID, user)
	if err != nil {
		return false, err
	}
	for _, s := range subjects {
		if err := holdRow(ctx, keys, anchor, appID, s.CID, actor, s.Subject, on, r); err != nil {
			return false, err
		}
	}
	action := "user.legal_hold_set"
	if !on {
		action = "user.legal_hold_released"
	}
	return true, audit.App(ctx, appID, actor, action, "user:"+string(user), map[string]any{"held": on, "reason_code": r.Code, "reason": r.Text})
}

// UserHash is the keyed hash that erasure requests use for a user.
func UserHash(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, user ids.UserID) (string, error) {
	return userHash(ctx, keys, appID, user)
}
