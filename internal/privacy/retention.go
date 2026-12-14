package privacy

import (
	"context"
	"crypto/ed25519"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/records"
)

// Retention runs the retention rules of one app at the time now (§10.4). Standard channels lose messages older than
// retention_days, 1,000 rows per transaction. A record channel without activity for record_retention_days loses
// the content keys of its subjects, each in its own transaction. A channel hold skips the channel; a user hold keeps
// that user's messages and subject. It returns the object keys of uploads that are now unreadable.
func Retention(ctx context.Context, inTx InTx, appID uuid.UUID, now time.Time) ([]string, error) {
	var types []*channeltypes.ChannelType
	if err := inTx(ctx, func(ctx context.Context) error {
		var err error
		types, err = channeltypes.List(ctx, appID)
		return err
	}); err != nil {
		return nil, err
	}
	var objects []string
	for _, ct := range types {
		days := ct.Config.RetentionDays
		if ct.Record {
			days = ct.Config.RecordRetentionDays
		}
		if days <= 0 {
			continue
		}
		before := now.Add(-time.Duration(days) * 24 * time.Hour)
		var cids []string
		if err := inTx(ctx, func(ctx context.Context) error {
			var err error
			cids, err = channels.OfType(ctx, appID, ct.ID().Name)
			return err
		}); err != nil {
			return objects, err
		}
		for _, cid := range cids {
			var held bool
			var keep []string
			if err := inTx(ctx, func(ctx context.Context) error {
				h, err := channels.HeldCIDs(ctx, appID, []string{cid})
				if err != nil {
					return err
				}
				held = h[cid]
				keep, err = channels.HeldUserMembers(ctx, appID, cid)
				return err
			}); err != nil {
				return objects, err
			}
			if held {
				continue
			}
			if !ct.Record {
				for {
					var n int64
					if err := inTx(ctx, func(ctx context.Context) error {
						var err error
						n, err = messages.PurgeOlder(ctx, appID, cid, before, keep)
						return err
					}); err != nil {
						return objects, err
					}
					if n < 1000 {
						break
					}
				}
				continue
			}
			objs, err := retireRecordChannel(ctx, inTx, appID, cid, before, keep)
			objects = append(objects, objs...)
			if err != nil {
				return objects, err
			}
		}
	}
	return objects, nil
}

// retireRecordChannel destroys the content keys of an inactive record channel's subjects, except subjects of users
// under a hold. It never touches a subject of another channel.
func retireRecordChannel(ctx context.Context, inTx InTx, appID uuid.UUID, cid string, before time.Time, keep []string) ([]string, error) {
	var subjects map[string]ids.UserID
	if err := inTx(ctx, func(ctx context.Context) error {
		last, err := records.LastActivity(ctx, appID, cid)
		if err != nil || last.IsZero() || !last.Before(before) {
			return err
		}
		if subjects, err = records.ChannelSubjects(ctx, appID, cid); err != nil {
			return err
		}
		if ok, err := records.SystemSubjectExists(ctx, appID, cid); err != nil || !ok {
			return err
		}
		subjects[records.System] = ""
		return nil
	}); err != nil {
		return nil, err
	}
	var objects []string
	for subject, user := range subjects {
		if user != "" && slices.Contains(keep, string(user)) {
			continue
		}
		err := inTx(ctx, func(ctx context.Context) error {
			objs, err := eraseSubject(ctx, appID, cid, subject, user, false)
			objects = append(objects, objs...)
			return err
		})
		if err != nil {
			return objects, err
		}
	}
	return objects, nil
}

// Anchor signs the chain head of every record channel of an app that changed since its last anchor (§10.4).
func Anchor(ctx context.Context, inTx InTx, appID uuid.UUID, key ed25519.PrivateKey) (int, error) {
	if key == nil {
		return 0, nil
	}
	var cids []string
	if err := inTx(ctx, func(ctx context.Context) error {
		var err error
		cids, err = records.ChangedChannels(ctx, appID)
		return err
	}); err != nil {
		return 0, err
	}
	n := 0
	for _, cid := range cids {
		if err := inTx(ctx, func(ctx context.Context) error {
			ok, err := records.AnchorHead(ctx, appID, cid, key)
			if ok {
				n++
			}
			return err
		}); err != nil {
			return n, err
		}
	}
	return n, nil
}
