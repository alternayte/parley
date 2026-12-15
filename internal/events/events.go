// Package events appends rows to event_log (D-21) and reads them with a snapshot cursor.
//
// Every change that clients see appends one row through Append, in the transaction of the change.
// event_log holds only IDs: never a name, a text or a rendered identity.
package events

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/tracing"
)

// Kind is the type of an event (Appendix C.3).
type Kind string

// Event kinds of Appendix C.3.
const (
	MessageNew          Kind = "message.new"
	MessageUpdated      Kind = "message.updated"
	MessageDeleted      Kind = "message.deleted"
	MessageRead         Kind = "message.read"
	ReactionNew         Kind = "reaction.new"
	ReactionDeleted     Kind = "reaction.deleted"
	ChannelCreated      Kind = "channel.created"
	ChannelUpdated      Kind = "channel.updated"
	ChannelDeleted      Kind = "channel.deleted"
	ChannelTruncated    Kind = "channel.truncated"
	ChannelHidden       Kind = "channel.hidden"
	ChannelVisible      Kind = "channel.visible"
	ChannelStageChanged Kind = "channel.stage_changed"
	MemberAdded         Kind = "member.added"
	MemberRemoved       Kind = "member.removed"
	MemberUpdated       Kind = "member.updated"
	UserPresenceChanged Kind = "user.presence.changed"
	UserUpdated         Kind = "user.updated"
	UserBanned          Kind = "user.banned"
	UserUnbanned        Kind = "user.unbanned"
	UserDeleted         Kind = "user.deleted"
	NotificationNew     Kind = "notification.new"
	NotificationRead    Kind = "notification.read"
	NotificationDeleted Kind = "notification.deleted"

	// Webhook and bridge only (Appendix C.3): sockets and sync never carry these.
	FlagNew                    Kind = "flag.new"
	ReportNew                  Kind = "report.new"
	NotificationPushRequested  Kind = "notification.push_requested"
	NotificationEmailRequested Kind = "notification.email_requested"
	ChannelLegalHoldChanged    Kind = "channel.legal_hold_changed"
	WebhookTest                Kind = "webhook.test"
)

// BackendOnly reports whether a kind goes only to webhooks and bridges (Appendix C.3).
func (k Kind) BackendOnly() bool {
	switch k {
	case FlagNew, ReportNew, NotificationPushRequested, NotificationEmailRequested, UserDeleted, ChannelLegalHoldChanged, WebhookTest:
		return true
	}
	return false
}

// Kinds lists every event kind that leaves Parley: Appendix C.3 and the webhook test event.
var Kinds = []Kind{MessageNew, MessageUpdated, MessageDeleted, MessageRead, ReactionNew, ReactionDeleted,
	ChannelCreated, ChannelUpdated, ChannelDeleted, ChannelTruncated, ChannelHidden, ChannelVisible, ChannelStageChanged,
	MemberAdded, MemberRemoved, MemberUpdated, UserPresenceChanged, UserUpdated, UserBanned, UserUnbanned, UserDeleted,
	NotificationNew, NotificationRead, NotificationDeleted, FlagNew, ReportNew, NotificationPushRequested,
	NotificationEmailRequested, ChannelLegalHoldChanged, WebhookTest}

// Event is one row to append. Refs holds IDs only.
type Event struct {
	AppID          uuid.UUID
	CID            string // channel events
	UserID         string // user events (standard channels only)
	Seq            int64  // events that change history
	Kind           Kind
	Refs           map[string]string // IDs only, never profile data
	Audience       []string          // restricted message audience; nil = all
	MembersVersion int64
}

// Row is a stored event.
type Row struct {
	ID             int64
	AppID          uuid.UUID
	CID            string
	UserID         string
	Seq            int64
	Kind           Kind
	Refs           map[string]string
	Audience       []string
	MembersVersion int64
	Partition      int
	CreatedAt      time.Time
	Trace          string // W3C traceparent of the request that wrote the event; "" without tracing
}

// Append writes e to event_log in the transaction of ctx and returns its ID.
func Append(ctx context.Context, e Event) (int64, error) {
	if e.CID == "" && e.UserID == "" {
		return 0, fmt.Errorf("event %s has neither a channel nor a user", e.Kind)
	}
	refs := e.Refs
	if refs == nil {
		refs = map[string]string{}
	}
	refsJSON, err := json.Marshal(refs)
	if err != nil {
		return 0, fmt.Errorf("encode refs: %w", err)
	}
	var id int64
	err = drel.MustFromContext(ctx).QueryRow(ctx, `
		INSERT INTO event_log (app_id, cid, user_id, seq, kind, refs, audience, members_version, dispatch_partition, trace)
		VALUES ($1, nullif($2, ''), nullif($3, ''), nullif($4, 0), $5, $6, $7, nullif($8, 0),
		        (abs(hashtextextended(coalesce(nullif($2, ''), $3), 0)) % (SELECT partitions FROM dispatch_config))::int,
		        nullif($9, ''))
		RETURNING id`,
		e.AppID, e.CID, e.UserID, e.Seq, string(e.Kind), refsJSON, e.Audience, e.MembersVersion, tracing.Parent(ctx)).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("append event %s: %w", e.Kind, err)
	}
	db.MarkEventWritten(ctx)
	return id, nil
}

// ValidPattern checks one event filter entry of a webhook or a bridge: an event type, a prefix pattern such as
// message.*, or *.
func ValidPattern(p string) bool {
	if p == "*" {
		return true
	}
	if prefix, ok := strings.CutSuffix(p, ".*"); ok {
		for _, k := range Kinds {
			if strings.HasPrefix(string(k), prefix+".") {
				return true
			}
		}
		return false
	}
	return slices.Contains(Kinds, Kind(p))
}

// MatchAny reports whether a kind matches a filter. An empty filter matches nothing; callers decide what empty
// means.
func MatchAny(filter []string, k Kind) bool {
	for _, p := range filter {
		if p == "*" || p == string(k) {
			return true
		}
		if prefix, ok := strings.CutSuffix(p, "*"); ok && strings.HasPrefix(string(k), prefix) {
			return true
		}
	}
	return false
}

// CountDay counts the events of one kind of an app with created_at on day (UTC). It reads the day's partition only.
func CountDay(ctx context.Context, appID uuid.UUID, kind Kind, day time.Time) (int64, error) {
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	var n int64
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM event_log
		WHERE app_id = $1 AND kind = $2 AND created_at >= $3 AND created_at < $3 + interval '1 day'`,
		appID, string(kind), start).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count events: %w", err)
	}
	return n, nil
}
