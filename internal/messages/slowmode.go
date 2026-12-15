package messages

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/channels"
)

// SlowModeError refuses a send inside the slow mode cooldown of a channel (§14).
type SlowModeError struct{ RetryAfter time.Duration }

func (e *SlowModeError) Error() string {
	return fmt.Sprintf("slow mode: wait %d s before the next message in this channel", e.Seconds())
}

// Seconds is the wait in whole seconds, at least 1.
func (e *SlowModeError) Seconds() int { return max(1, int(math.Ceil(e.RetryAfter.Seconds()))) }

// slowModeExempt reports whether a caller sends without the cooldown: the server, an app moderator or admin, and
// a channel moderator (§14 "users without a moderator role").
func slowModeExempt(c Caller, m *channels.Member) bool {
	if c.Server || c.AppRole == "moderator" || c.AppRole == "admin" {
		return true
	}
	return m != nil && m.ChannelRole == channels.RoleModerator
}

// checkSlowMode refuses a send when the sender's last message in the channel is newer than the cooldown. who is
// the sender as the channel's rows name it (a subject ID in a record channel).
func checkSlowMode(ctx context.Context, appID uuid.UUID, ch *channels.Channel, c Caller, who string) error {
	if ch.SlowModeS <= 0 || who == "" || c.Server {
		return nil
	}
	m, err := channels.GetMember(ctx, appID, ch.CID(), c.UserID)
	if err != nil && !errors.Is(err, channels.ErrNotMember) {
		return err
	}
	if slowModeExempt(c, m) {
		return nil
	}
	col := "user_id"
	if ch.Record {
		col = "subject_id"
	}
	var last time.Time
	err = drel.MustFromContext(ctx).QueryRow(ctx, `SELECT created_at FROM messages
		WHERE app_id = $1 AND cid = $2 AND `+col+` = $3 AND created_at > now() - make_interval(secs => $4)
		ORDER BY seq DESC LIMIT 1`, appID, ch.ID().CID, who, ch.SlowModeS).Scan(&last)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check slow mode: %w", err)
	}
	return &SlowModeError{RetryAfter: time.Until(last.Add(time.Duration(ch.SlowModeS) * time.Second))}
}
