package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/users"
)

// TopicPush is the outbox topic of a push to the devices of one user (§13.2).
const TopicPush = "deliver.push"

// PushWindow is the push throttle of §13.2: at most one alert per user per channel in this time.
const PushWindow = 10 * time.Second

// Delivery modes of push and email (§6.1).
const (
	ModeBuiltin  = "builtin"
	ModeDelegate = "delegate"
	ModeOff      = "off"
)

// PushJob is the payload of a deliver.push row. It holds references only (D-06); the deliver endpoint renders the
// content at send time.
type PushJob struct {
	AppID      uuid.UUID   `json:"app_id"`
	UserID     string      `json:"user_id"`
	EventLogID int64       `json:"event_log_id"`
	BadgeOnly  bool        `json:"badge_only,omitempty"`
	Attempt    int         `json:"attempt"`
	DeliveryID uuid.UUID   `json:"delivery_id"`
	Devices    []uuid.UUID `json:"devices,omitempty" doc:"A retry: only these devices"`
}

// QueuePush writes the row of one attempt of a push delivery.
func QueuePush(ctx context.Context, j PushJob, at time.Time) (bool, error) {
	return insertOutbox(ctx, rowID(j.DeliveryID, "", j.Attempt), TopicPush, "push:"+j.AppID.String()+":"+j.UserID, j, at)
}

// pushMode returns the push delivery mode of an app.
func pushMode(ctx context.Context, appID uuid.UUID) (string, error) {
	a, err := apps.Get(ctx, appID)
	if err != nil {
		return "", err
	}
	if a.Settings.PushMode == "" {
		return ModeBuiltin, nil
	}
	return a.Settings.PushMode, nil
}

// pushTargets removes the users who are connected now, or who turned push off for the category.
func pushTargets(ctx context.Context, appID uuid.UUID, list []ids.UserID, category string) ([]ids.UserID, error) {
	if len(list) == 0 {
		return nil, nil
	}
	conn, err := users.Connected(ctx, appID, list)
	if err != nil {
		return nil, err
	}
	off, err := notifications.Off(ctx, appID, list, category, "push")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list, func(u ids.UserID) bool { return conn[u] || off[u] }), nil
}

// withDevices keeps the users who have a device: a builtin push to a user without one does nothing.
func withDevices(ctx context.Context, appID uuid.UUID, list []ids.UserID) ([]ids.UserID, error) {
	if len(list) == 0 {
		return nil, nil
	}
	has, err := users.HaveDevices(ctx, appID, list)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list, func(u ids.UserID) bool { return !has[u] }), nil
}

// throttle reports whether a user may get an alert for a channel now, and records the alert when so.
func throttle(ctx context.Context, appID uuid.UUID, user ids.UserID, cid string, window time.Duration) (bool, error) {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `
		INSERT INTO push_state (app_id, user_id, cid, last_alert_at) VALUES ($1, $2, $3, now())
		ON CONFLICT (app_id, user_id, cid) DO UPDATE SET last_alert_at = now()
		WHERE push_state.last_alert_at <= now() - make_interval(secs => $4)`,
		appID, string(user), cid, window.Seconds())
	if err != nil {
		return false, fmt.Errorf("push throttle: %w", err)
	}
	return n == 1, nil
}

// requestPush writes the push of one recipient: an outbox row in builtin mode, or a notification.push_requested
// event for webhooks and bridges in delegate mode (§13.4).
func requestPush(ctx context.Context, mode string, r events.Row, user ids.UserID, badgeOnly bool) error {
	if mode == ModeDelegate {
		refs := map[string]string{"event_log_id": strconv.FormatInt(r.ID, 10), "recipient": string(user)}
		if badgeOnly {
			refs["badge_only"] = "true"
		}
		_, err := events.Append(ctx, events.Event{AppID: r.AppID, UserID: string(user), Kind: events.NotificationPushRequested, Refs: refs})
		return err
	}
	j := PushJob{AppID: r.AppID, UserID: string(user), EventLogID: r.ID, BadgeOnly: badgeOnly,
		DeliveryID: DeliveryID("push:"+string(user), r.ID)}
	_, err := QueuePush(ctx, j, time.Now())
	return err
}

// pushForMessage writes the pushes of a new message (§13.2): to members who can see it, are offline, have not muted
// the channel or the sender, and whose notify level matches. A member in the throttle window gets a badge update.
// The same members are marked due an email digest.
func pushForMessage(ctx context.Context, keys *apps.Keyring, r events.Row, msg *messages.Message, sender ids.UserID, skip []string, window time.Duration) (int, error) {
	if msg.Silent {
		return 0, nil
	}
	cands, err := channels.PushCandidates(ctx, r.AppID, ids.CID(r.CID), sender, msg.Audience, skip)
	if err != nil {
		return 0, err
	}
	var list []ids.UserID
	for _, c := range cands {
		if c.NotifyLevel == "mentions" && !slices.Contains(msg.Mentions, string(c.UserID)) {
			continue
		}
		list = append(list, c.UserID)
	}
	if sender != "" && len(list) > 0 {
		muters, err := users.Muters(ctx, r.AppID, sender, list)
		if err != nil {
			return 0, err
		}
		if len(muters) > 0 {
			// In a policy channel a user mute applies only to a sender that the muter sees at full there (§7.5).
			ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
			if err != nil {
				return 0, err
			}
			set, err := render.Load(ctx, keys, r.AppID, ch, []ids.UserID{sender})
			if err != nil {
				return 0, err
			}
			list = slices.DeleteFunc(list, func(u ids.UserID) bool {
				return slices.Contains(muters, u) && set.Ref(render.Viewer{UserID: u}, sender).Level() == disclosure.Full
			})
		}
	}
	if len(list) == 0 {
		return 0, nil
	}
	conn, err := users.Connected(ctx, r.AppID, list)
	if err != nil {
		return 0, err
	}
	list = slices.DeleteFunc(list, func(u ids.UserID) bool { return conn[u] })
	// The offline recipients are due an email digest unless a socket of theirs opens first (§13.3).
	if err := notifications.MarkPending(ctx, r.AppID, list, r.CreatedAt); err != nil {
		return 0, err
	}
	mode, err := pushMode(ctx, r.AppID)
	if err != nil || mode == ModeOff || len(list) == 0 {
		return 0, err
	}
	off, err := notifications.Off(ctx, r.AppID, list, notifications.CategoryMessages, "push")
	if err != nil {
		return 0, err
	}
	list = slices.DeleteFunc(list, func(u ids.UserID) bool { return off[u] })
	if mode == ModeBuiltin {
		if list, err = withDevices(ctx, r.AppID, list); err != nil {
			return 0, err
		}
	}
	for _, u := range list {
		alert, err := throttle(ctx, r.AppID, u, r.CID, window)
		if err != nil {
			return 0, err
		}
		if err := requestPush(ctx, mode, r, u, !alert); err != nil {
			return 0, err
		}
	}
	return len(list), nil
}

// pushForNotification writes the push of a new notification when its recipient is offline and has push on for its
// category (§13.2).
func pushForNotification(ctx context.Context, r events.Row) (int, error) {
	id, err := uuid.Parse(r.Refs["notification_id"])
	if err != nil {
		return 0, fmt.Errorf("event %d: notification_id: %w", r.ID, err)
	}
	n, err := notifications.Get(ctx, r.AppID, id)
	if errors.Is(err, notifications.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	mode, err := pushMode(ctx, r.AppID)
	if err != nil || mode == ModeOff {
		return 0, err
	}
	list, err := pushTargets(ctx, r.AppID, []ids.UserID{n.UserID}, n.Category)
	if err == nil && mode == ModeBuiltin {
		list, err = withDevices(ctx, r.AppID, list)
	}
	if err != nil || len(list) == 0 {
		return 0, err
	}
	return 1, requestPush(ctx, mode, r, n.UserID, false)
}

// ForgetUser removes the push throttle rows of a user (§16): they name the user and serve no purpose after an
// erasure. Pending push rows find no user at send time and deliver nothing.
func ForgetUser(ctx context.Context, appID uuid.UUID, user ids.UserID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM push_state WHERE app_id = $1 AND user_id = $2`, appID, string(user)); err != nil {
		return fmt.Errorf("forget push state: %w", err)
	}
	return nil
}
