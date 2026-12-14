package messages

import (
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/db"
)

// Message is a post in a channel (§5 messages).
type Message struct {
	drel.Model[uuid.UUID] `db:"table=messages"`
	AppID                 uuid.UUID  `db:"app_id"`
	CID                   string     `db:"cid"`
	Record                bool       `db:"record"`
	Seq                   int64      `db:"seq"`
	UserID                *string    `db:"user_id"`
	SubjectID             *string    `db:"subject_id"`
	CurrentRevision       int        `db:"current_revision"`
	Type                  string     `db:"type"`
	ParentID              *uuid.UUID `db:"parent_id"`
	QuotedID              *uuid.UUID `db:"quoted_id"`
	ShowInChannel         bool       `db:"show_in_channel"`
	Text                  string     `db:"text"`
	Attachments           db.JSON    `db:"attachments"`
	Mentions              []string   `db:"mentions,type=text[]"`
	Audience              []string   `db:"audience,type=text[]"`
	Custom                db.JSON    `db:"custom"`
	Preview               *db.JSON   `db:"preview"`
	Silent                bool       `db:"silent"`
	ClientMsgID           *string    `db:"client_msg_id"`
	Revision              int        `db:"revision"`
	DeletedAt             *time.Time `db:"deleted_at"`
	Erased                bool       `db:"erased"`
	ReplyCount            int        `db:"reply_count"`
	ThreadParticipants    []string   `db:"thread_participants,type=text[]"`

	decrypted bool // a record message whose content Decrypt filled
}

// Reaction is one reaction of one user on one message (§5 reactions).
type Reaction struct {
	drel.Model[uuid.UUID] `db:"table=reactions"`
	AppID                 uuid.UUID `db:"app_id"`
	MessageID             uuid.UUID `db:"message_id,references=messages,on_delete=cascade"`
	CID                   string    `db:"cid"`
	UserID                *string   `db:"user_id"`
	SubjectID             *string   `db:"subject_id"`
	Type                  string    `db:"type"`
	Score                 int       `db:"score"`
}
