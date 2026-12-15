package render

import (
	"time"

	"github.com/alternayte/parley/internal/disclosure"
)

// Event is a realtime event, a sync item and (later) a webhook body, as one viewer sees it (Appendix C.3).
type Event struct {
	Type        string                     `json:"type"`
	CID         string                     `json:"cid,omitempty"`
	Seq         int64                      `json:"seq,omitempty"`
	CreatedAt   time.Time                  `json:"created_at,omitzero"`
	Message     *Message                   `json:"message,omitempty"`
	Channel     *Channel                   `json:"channel,omitempty"`
	Member      *Member                    `json:"member,omitempty"`
	User        *disclosure.ParticipantRef `json:"user,omitempty"`
	LastReadSeq int64                      `json:"last_read_seq,omitempty"`
	ReadCount   *int                       `json:"read_count,omitempty" doc:"message.read in a policy channel with receipts count: the members who read up to last_read_seq"`
	Reaction    *Reaction                  `json:"reaction,omitempty"`
	ParentID    string                     `json:"parent_id,omitempty" doc:"typing in a thread: the parent message"`
	Online      *bool                      `json:"online,omitempty" doc:"user.presence.changed: the new state"`
	Reason      string                     `json:"reason,omitempty" doc:"channel.stage_changed: stage, signed or upgraded"`
	// Moderation events (§14).
	Flag      *Flag      `json:"flag,omitempty" doc:"flag.new and report.new: the flag or the report"`
	ExpiresAt *time.Time `json:"expires_at,omitempty" doc:"user.banned: the end of the ban; left out for a ban without an end"`
	// Notification events (§13.1).
	Notification   *Notification `json:"notification,omitempty" doc:"notification.new: the new notification"`
	NotificationID string        `json:"notification_id,omitempty" doc:"notification.read and notification.deleted: the notification"`
	All            bool          `json:"all,omitempty" doc:"notification.read: every notification of the user is read"`
	// Delegate mode (§13.4): only full webhooks and bridges get these events.
	Recipient    string        `json:"recipient,omitempty" parley:"recipient" doc:"notification.push_requested: the user to notify"`
	Push         *PushContent  `json:"push,omitempty" doc:"notification.push_requested: the rendered title, body and data; left out for a badge update"`
	Badge        *int          `json:"badge,omitempty" doc:"notification.push_requested: the badge number for the recipient"`
	CauseEventID int64         `json:"cause_event_id,omitempty" doc:"notification.push_requested: the event that caused it"`
	Email        *EmailContent `json:"email,omitempty" doc:"notification.email_requested: the rendered digest"`
}

// EmailContent is a digest for delegate mode (§13.4): what a built-in digest would send, without an unsubscribe
// link; the customer's system adds its own.
type EmailContent struct {
	DigestID string        `json:"digest_id"`
	Subject  string        `json:"subject"`
	Text     string        `json:"text"`
	HTML     string        `json:"html"`
	Digest   DigestContent `json:"digest"`
}

// Reaction is one reaction in a reaction.new or reaction.deleted event.
type Reaction struct {
	MessageID string                     `json:"message_id"`
	Type      string                     `json:"type"`
	User      *disclosure.ParticipantRef `json:"user,omitempty" doc:"Left out when the policy shows reaction counts only, or for a hidden author"`
}

func (Event) parleyPayload() {}

// SeqSkip is a contentless placeholder for a seq the viewer may not see (D-08). It has no other field.
type SeqSkip struct {
	Type string `json:"type" enum:"seq.skip"`
	CID  string `json:"cid"`
	Seq  int64  `json:"seq"`
}

func (SeqSkip) parleyPayload() {}

// NewSeqSkip builds a seq.skip frame.
func NewSeqSkip(cid string, seq int64) SeqSkip { return SeqSkip{Type: "seq.skip", CID: cid, Seq: seq} }
