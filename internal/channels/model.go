package channels

import (
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/db"
)

// Key is the primary key of a channel.
type Key struct {
	AppID uuid.UUID `db:"app_id"`
	CID   string    `db:"cid"`
}

// Channel is a conversation (§5 channels).
type Channel struct {
	drel.Model[Key] `db:"table=channels"`
	Type            string     `db:"type"`
	ChannelID       string     `db:"channel_id"`
	Name            string     `db:"name"`
	Image           string     `db:"image"`
	Custom          db.JSON    `db:"custom"`
	CreatedBy       string     `db:"created_by"`
	DistinctHash    *string    `db:"distinct_hash"`
	MemberCount     int        `db:"member_count"`
	MembersVersion  int64      `db:"members_version"`
	LastSeq         int64      `db:"last_seq"`
	LastMessageAt   *time.Time `db:"last_message_at"`
	Frozen          bool       `db:"frozen"`
	DeletedAt       *time.Time `db:"deleted_at"`
	Record          bool       `db:"record"`
	PolicyVersionID *uuid.UUID `db:"policy_version_id"`
	PolicySnapshot  db.JSON    `db:"policy_snapshot"`
	PolicyStage     string     `db:"policy_stage"`
	LegalHold       bool       `db:"legal_hold"`
	SlowModeS       int        `db:"slow_mode_s"`
}

// MemberKey is the primary key of a membership.
type MemberKey struct {
	AppID  uuid.UUID `db:"app_id"`
	CID    string    `db:"cid"`
	UserID string    `db:"user_id"`
}

// Member is a user in a channel (§5 channel_members).
type Member struct {
	drel.Model[MemberKey] `db:"table=channel_members"`
	ChannelRole           string     `db:"channel_role"`
	Party                 string     `db:"party"`
	AliasNo               int        `db:"alias_no"`
	SignedAt              *time.Time `db:"signed_at"`
	JoinedAt              time.Time  `db:"joined_at"`
	LeftAt                *time.Time `db:"left_at"`
	LastReadSeq           int64      `db:"last_read_seq"`
	LastReadAt            *time.Time `db:"last_read_at"`
	UnreadCount           int        `db:"unread_count"`
	UnreadMentions        int        `db:"unread_mentions"`
	LastVisibleSeq        int64      `db:"last_visible_seq"`
	LastVisibleAt         *time.Time `db:"last_visible_at"`
	NotifyLevel           string     `db:"notify_level"`
	MutedUntil            *time.Time `db:"muted_until"`
	BannedUntil           *time.Time `db:"banned_until"`
	Hidden                bool       `db:"hidden"`
}
