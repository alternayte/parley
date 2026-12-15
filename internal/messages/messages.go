// Package messages holds the send path, history, edits and deletes.
package messages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/modrules"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/users"
)

// Message types (§5).
const (
	TypeRegular = "regular"
	TypeReply   = "reply"
	TypeSystem  = "system"
	TypeDeleted = "deleted"
)

// Limits of the send path.
const (
	MaxHistoryLimit = 100
	MaxAttachments  = 30
)

// Errors of the messages feature.
var (
	ErrNotFound     = errors.New("message not found")
	ErrInvalid      = errors.New("invalid message")
	ErrForbidden    = errors.New("the action is not allowed")
	ErrHookRejected = errors.New("the before-send hook refused the message")
	ErrTooLong      = errors.New("the message text is too long")
	ErrFrozen       = errors.New("the channel is frozen")
	ErrDuplicateKey = errors.New("a message with this client_msg_id is being written")
	// ErrRecordChannel refuses a change of stored events in a record channel (REQ-REC-008).
	ErrRecordChannel = errors.New("a record channel keeps every event: it refuses this change")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Caller is who acts: a user (with an app role), or the server.
type Caller struct {
	Server  bool
	UserID  ids.UserID
	AppRole string
}

// SendInput is a new message.
type SendInput struct {
	CID           ids.CID
	UserID        ids.UserID // the sender; empty with System
	Text          string
	Custom        json.RawMessage
	Mentions      []ids.UserID
	ParentID      *uuid.UUID
	ShowInChannel bool
	QuotedID      *uuid.UUID
	Silent        bool
	System        bool
	ClientMsgID   string
	Attachments   []AttachmentInput
	Audience      []string // policy channels: the parties that may see the message (§9.7)
	// ConfirmNameGuard sends a text that the name guard warns about (§9.9).
	ConfirmNameGuard bool
	// Hook is the before-send hook of §4.1 step 3, from app; nil calls no hook. A rewrite runs every check again.
	Hook func(ctx context.Context, call HookCall) (*HookAnswer, error)
	// Flag files a flag for a message that a blocklist in flag mode matched (§14), from app; nil files none.
	Flag FlagFunc
}

// FlagFunc files a flag on a message for a blocklist in flag mode, in the transaction of ctx.
type FlagFunc func(ctx context.Context, m *Message, list string) error

// HookCall is the message that the before-send hook judges, after the checks of §4.1 step 2.
type HookCall struct {
	Channel  *channels.Channel
	Sender   ids.UserID // empty for a system message
	Input    SendInput
	Mentions []string // user IDs (subject IDs in a record channel)
	Audience []string
}

// HookAnswer is the decision of the hook. A nil answer allows the message.
type HookAnswer struct {
	Reject  bool
	Reason  string
	Rewrite *HookRewrite
}

// HookRewrite holds the fields a rewrite changes: text, custom and attachments (§12.2).
type HookRewrite struct {
	Text        *string
	Custom      json.RawMessage
	Attachments *[]AttachmentInput
}

// Sent is the result of a send.
type Sent struct {
	Message *Message
	New     bool // false when client_msg_id matched an earlier send
}

// Authorize checks a grant for a caller in a channel (§6.3).
func Authorize(ctx context.Context, appID uuid.UUID, ch *channels.Channel, c Caller, action channeltypes.Action) (*channels.Member, error) {
	ct, err := channeltypes.Get(ctx, appID, ch.Type)
	if err != nil {
		return nil, err
	}
	if c.Server {
		return nil, nil
	}
	m, err := channels.GetMember(ctx, appID, ch.CID(), c.UserID)
	if err != nil && !errors.Is(err, channels.ErrNotMember) {
		return nil, err
	}
	role := ""
	if m != nil {
		role = m.ChannelRole
	}
	if !channeltypes.Allowed(ct.Config, false, c.AppRole, role, action) {
		if m == nil {
			return nil, channels.ErrNotMember
		}
		return m, fmt.Errorf("%w: %s", ErrForbidden, action)
	}
	return m, nil
}

// Send runs the checks of §4.1 step 2 and writes the message in the transaction of ctx (§4.1 step 4).
func Send(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, c Caller, in SendInput) (*Sent, error) {
	ch, err := channels.Get(ctx, appID, in.CID)
	if err != nil {
		return nil, err
	}
	ct, err := channeltypes.Get(ctx, appID, ch.Type)
	if err != nil {
		return nil, err
	}
	sender := in.UserID
	if !c.Server {
		sender = c.UserID
		if in.System {
			return nil, fmt.Errorf("%w: system messages need a server token", ErrForbidden)
		}
	}
	if !in.System && sender == "" {
		return nil, invalid("user_id is required unless the message is a system message")
	}
	who, err := person(ctx, keys, appID, ch, sender)
	if err != nil {
		return nil, err
	}
	if in.ClientMsgID != "" && who != "" {
		if prev, err := byClientMsgID(ctx, appID, ch, who, in.ClientMsgID); err != nil {
			return nil, err
		} else if prev != nil {
			return &Sent{Message: prev}, nil
		}
	}
	if sender != "" {
		if !c.Server {
			if _, err := Authorize(ctx, appID, ch, c, channeltypes.SendMessage); err != nil {
				return nil, err
			}
		} else if _, err := channels.GetMember(ctx, appID, in.CID, sender); err != nil {
			if _, uerr := users.Get(ctx, appID, sender); uerr != nil {
				return nil, invalid("user %s does not exist", sender)
			}
		}
	}
	if ch.Frozen {
		return nil, ErrFrozen
	}
	if err := modrules.CheckBan(ctx, sender, ch.ID().CID); err != nil {
		return nil, err
	}
	if !c.Server {
		if err := checkDistinctBlock(ctx, appID, ch, sender); err != nil {
			return nil, err
		}
		if err := checkSlowMode(ctx, appID, ch, c, who); err != nil {
			return nil, err
		}
	}
	if err := checkContent(ct.Config, in.Text, in.Custom); err != nil {
		return nil, err
	}
	// Blocklists apply to every message of a person; a system message comes from the customer's backend (§14).
	var flagged []string
	if !in.System {
		v, err := modrules.Check(ctx, ct.Config.Blocklists, in.Text)
		if err != nil {
			return nil, err
		}
		in.Text, flagged = v.Text, v.Flagged
	}
	attachments, err := checkAttachments(ctx, appID, ch, sender, c.Server, in.Attachments)
	if err != nil {
		return nil, err
	}
	if len(in.ClientMsgID) > 255 {
		return nil, invalid("client_msg_id is at most 255 characters")
	}
	view, err := policyView(ctx, keys, ch)
	if err != nil {
		return nil, err
	}
	mentions := resolveMentions(view, sender, c.Server, in.Mentions)
	if ch.Record {
		refs := make([]string, 0, len(mentions))
		for _, u := range mentions {
			r, err := person(ctx, keys, appID, ch, ids.UserID(u))
			if err != nil {
				return nil, err
			}
			refs = append(refs, r)
		}
		mentions = refs
	}
	msgType := TypeRegular
	var parent, quoted *Message
	if in.System {
		msgType = TypeSystem
	}
	if in.ParentID != nil {
		msgType = TypeReply
		if !ct.Config.Features.Threads {
			return nil, fmt.Errorf("%w: threads are off for this channel type", ErrForbidden)
		}
		p, err := Get(ctx, appID, *in.ParentID)
		if err != nil || p.CID != string(in.CID) || p.ParentID != nil || !canSee(view, sender, c.Server, p) {
			return nil, invalid("parent_id must name a top-level message of this channel")
		}
		parent = p
	}
	if in.QuotedID != nil {
		q, err := Get(ctx, appID, *in.QuotedID)
		if err != nil || q.CID != string(in.CID) || !canSee(view, sender, c.Server, q) {
			return nil, invalid("quoted_message_id must name a message of this channel")
		}
		quoted = q
	}
	audience, err := checkAudience(view, sender, c.Server, in.Audience, parent, quoted)
	if err != nil {
		return nil, err
	}
	if len(audience) > 0 && !c.Server && parent == nil {
		if _, err := Authorize(ctx, appID, ch, c, channeltypes.UseAudience); err != nil {
			return nil, err
		}
	}
	if err := checkNameGuard(ctx, appID, view, sender, in.ConfirmNameGuard, append([]string{in.Text}, attachmentNames(ctx, appID, attachments)...)...); err != nil {
		return nil, err
	}
	if in.Hook != nil {
		ans, err := in.Hook(ctx, HookCall{Channel: ch, Sender: sender, Input: in, Mentions: mentions, Audience: audience})
		if err != nil {
			return nil, err
		}
		if ans != nil && ans.Reject {
			return nil, fmt.Errorf("%w: %s", ErrHookRejected, ans.Reason)
		}
		if ans != nil && ans.Rewrite != nil {
			// A rewrite runs all checks of §4.1 step 2 again, and calls no hook a second time (§12.2).
			next := in
			next.Hook = nil
			if ans.Rewrite.Text != nil {
				next.Text = *ans.Rewrite.Text
			}
			if ans.Rewrite.Custom != nil {
				next.Custom = ans.Rewrite.Custom
			}
			if ans.Rewrite.Attachments != nil {
				next.Attachments = *ans.Rewrite.Attachments
			}
			return Send(ctx, keys, appID, c, next)
		}
	}

	seq, ch, err := channels.NextSeq(ctx, appID, in.CID)
	if err != nil {
		return nil, err
	}
	id := uuid.New()
	var clientMsgID *string
	if in.ClientMsgID != "" {
		v := in.ClientMsgID
		clientMsgID = &v
	}
	// A record message keeps its person as a subject and its content in the record log (§10.1).
	var userID, subjectID *string
	text, custom := in.Text, db.JSON{Raw: in.Custom}.Object().Raw
	if ch.Record {
		subjectID = &who
		text, custom = "", []byte("{}")
	} else if sender != "" {
		v := string(sender)
		userID = &v
	}
	tx := drel.MustFromContext(ctx)
	_, err = tx.Exec(ctx, `
		INSERT INTO messages (id, app_id, cid, record, seq, user_id, subject_id, current_revision, type, parent_id, quoted_id,
			show_in_channel, text, attachments, mentions, audience, custom, silent, client_msg_id, revision, erased,
			reply_count, thread_participants)
		VALUES ($1, $2, $3, $4, $5, $6, $18, 1, $7, $8, $9, $10, $11, $16, $12, $17, $13, $14, $15, 1, false, 0, '{}')`,
		id, appID, string(in.CID), ch.Record, seq, userID, msgType, in.ParentID, in.QuotedID, in.ShowInChannel,
		text, mentions, custom, in.Silent, clientMsgID, attachments, audience, subjectID)
	if errors.Is(err, drel.ErrUniqueViolation) {
		return nil, ErrDuplicateKey
	}
	if err != nil {
		return nil, fmt.Errorf("insert message: %w", err)
	}
	if in.ParentID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE messages SET reply_count = reply_count + 1,
				thread_participants = CASE WHEN $3::text IS NULL OR $3 = ANY(thread_participants) THEN thread_participants
				                           ELSE array_append(thread_participants, $3) END,
				updated_at = now()
			WHERE app_id = $1 AND id = $2`, appID, *in.ParentID, nilIfEmpty(who)); err != nil {
			return nil, fmt.Errorf("update thread: %w", err)
		}
	}
	if ch.Record {
		names, err := displayNames(ctx, keys, appID, attachments)
		if err != nil {
			return nil, err
		}
		data := map[string]any{"message_id": id.String(), "seq": seq, "parent_id": uuidOrNil(in.ParentID),
			"quoted_id": uuidOrNil(in.QuotedID), "audience": anyList(audience), "attachment_ids": attachmentIDs(attachments),
			"mention_subject_ids": anyList(mentions)}
		if _, err := records.Append(ctx, keys, appID, string(in.CID), records.Row{Kind: records.MessagePosted, Subject: who,
			MessageID: &id, Revision: 1, Audience: audience, Data: data,
			Content: records.Content{Text: in.Text, Names: names, Custom: db.JSON{Raw: in.Custom}.Object().Raw}}); err != nil {
			return nil, err
		}
		if ct.Config.Features.Search {
			if err := records.Index(ctx, appID, string(in.CID), id, who, in.Text); err != nil {
				return nil, err
			}
		}
	}
	refs := map[string]string{"message_id": id.String()}
	if who != "" {
		refs["user"] = who
	}
	if in.ParentID != nil {
		refs["parent_id"] = in.ParentID.String()
	}
	if in.Silent {
		refs["silent"] = "true"
	}
	if _, err := events.Append(ctx, events.Event{AppID: appID, CID: string(in.CID), Seq: seq, Kind: events.MessageNew,
		Refs: refs, Audience: audience, MembersVersion: ch.MembersVersion}); err != nil {
		return nil, err
	}
	// A new message shows a hidden channel again (§7.1).
	if _, err := tx.Exec(ctx, `UPDATE channel_members SET hidden = false WHERE app_id = $1 AND cid = $2 AND hidden AND left_at IS NULL`,
		appID, string(in.CID)); err != nil {
		return nil, fmt.Errorf("show hidden channel: %w", err)
	}
	msg, err := Get(ctx, appID, id)
	if err != nil {
		return nil, err
	}
	if err := fileFlags(ctx, in.Flag, msg, flagged); err != nil {
		return nil, err
	}
	return &Sent{Message: msg, New: true}, nil
}

// fileFlags files one flag per blocklist in flag mode that matched a message.
func fileFlags(ctx context.Context, flag FlagFunc, m *Message, lists []string) error {
	if flag == nil {
		return nil
	}
	for _, l := range lists {
		if err := flag(ctx, m, l); err != nil {
			return err
		}
	}
	return nil
}

// checkDistinctBlock refuses a send in a distinct 1:1 channel when the other member blocked the sender (§7.5).
func checkDistinctBlock(ctx context.Context, appID uuid.UUID, ch *channels.Channel, sender ids.UserID) error {
	if ch.DistinctHash == nil || ch.MemberCount != 2 {
		return nil
	}
	ms, err := channels.ListMembers(ctx, appID, ch.CID(), 2)
	if err != nil {
		return err
	}
	var others []ids.UserID
	for _, m := range ms {
		if id := ids.UserID(m.ID().UserID); id != sender {
			others = append(others, id)
		}
	}
	blockers, err := users.Blockers(ctx, appID, sender, others)
	if err != nil {
		return err
	}
	if len(blockers) > 0 {
		return fmt.Errorf("%w: %s", ErrForbidden, channeltypes.SendMessage)
	}
	return nil
}

func checkContent(cfg channeltypes.Config, text string, custom json.RawMessage) error {
	if n := utf8.RuneCountInString(text); n > cfg.MaxMessageLength {
		return fmt.Errorf("%w: %d characters, the limit is %d", ErrTooLong, n, cfg.MaxMessageLength)
	}
	if err := users.ValidateCustom(custom); err != nil {
		return invalid("custom must be a JSON object of at most 5 KB")
	}
	return nil
}

func byClientMsgID(ctx context.Context, appID uuid.UUID, ch *channels.Channel, who string, key string) (*Message, error) {
	by := Messages.UserID.Eq(ptr(who))
	if ch.Record {
		by = Messages.SubjectID.Eq(ptr(who))
	}
	m, err := drel.NewTxRepository(drel.MustFromContext(ctx), MessageMeta).AsNoTracking().
		Where(drel.And(Messages.AppID.Eq(appID), Messages.CID.Eq(ch.ID().CID), by, Messages.ClientMsgID.Eq(&key))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load message: %w", err)
	}
	if m == nil {
		return nil, nil
	}
	return m, hydrate(ctx, appID, m)
}

func ptr[T any](v T) *T { return &v }

// Get returns a message (deleted ones included, with type deleted).
func Get(ctx context.Context, appID uuid.UUID, id uuid.UUID) (*Message, error) {
	m, err := drel.NewTxRepository(drel.MustFromContext(ctx), MessageMeta).AsNoTracking().
		Where(drel.And(Messages.AppID.Eq(appID), Messages.ID.Eq(id))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load message: %w", err)
	}
	if m == nil {
		return nil, ErrNotFound
	}
	return m, hydrate(ctx, appID, m)
}

// GetMany returns the messages among idList that exist, keyed by ID.
func GetMany(ctx context.Context, appID uuid.UUID, idList []uuid.UUID) (map[uuid.UUID]*Message, error) {
	out := map[uuid.UUID]*Message{}
	if len(idList) == 0 {
		return out, nil
	}
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), MessageMeta).AsNoTracking().
		Where(drel.And(Messages.AppID.Eq(appID), Messages.ID.In(idList...))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load messages: %w", err)
	}
	if err := hydrate(ctx, appID, list...); err != nil {
		return nil, err
	}
	for _, m := range list {
		out[m.ID()] = m
	}
	return out, nil
}

// EditInput changes a message. Nil fields stay as they are.
type EditInput struct {
	Text        *string
	Custom      json.RawMessage
	Attachments *[]AttachmentInput
	// ConfirmNameGuard saves a text that the name guard warns about (§9.9).
	ConfirmNameGuard bool
	// Flag files a flag when a blocklist in flag mode matches the new text (§14).
	Flag FlagFunc
}

// Edit changes the text or custom data of a message (§7.2) and increases its revision.
func Edit(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, c Caller, id uuid.UUID, in EditInput) (*Message, error) {
	m, err := Get(ctx, appID, id)
	if err != nil {
		return nil, err
	}
	if m.Type == TypeDeleted {
		return nil, ErrNotFound
	}
	ch, err := channels.Get(ctx, appID, ids.CID(m.CID))
	if err != nil {
		return nil, err
	}
	ct, err := channeltypes.Get(ctx, appID, ch.Type)
	if err != nil {
		return nil, err
	}
	if !c.Server {
		action := channeltypes.UpdateAnyMessage
		if m.UserID != nil && *m.UserID == string(c.UserID) {
			action = channeltypes.UpdateOwnMessage
		}
		if _, err := Authorize(ctx, appID, ch, c, action); err != nil {
			if !errors.Is(err, ErrForbidden) || action == channeltypes.UpdateAnyMessage {
				return nil, err
			}
			if _, err2 := Authorize(ctx, appID, ch, c, channeltypes.UpdateAnyMessage); err2 != nil {
				return nil, err
			}
		}
	}
	if ch.Frozen {
		return nil, ErrFrozen
	}
	if !c.Server {
		if err := modrules.CheckBan(ctx, c.UserID, ch.ID().CID); err != nil {
			return nil, err
		}
	}
	if ch.Record {
		if err := Decrypt(ctx, keys, appID, m); err != nil {
			return nil, err
		}
		if m.Erased {
			return nil, ErrNotFound
		}
	}
	text := m.Text
	if in.Text != nil {
		text = *in.Text
	}
	custom := m.Custom
	if len(in.Custom) > 0 {
		custom = db.JSON{Raw: in.Custom}.Object()
	}
	if err := checkContent(ct.Config, text, custom.Raw); err != nil {
		return nil, err
	}
	// An edit runs the blocklists of a send (§7.2); an unchanged text of a system message stays as it is.
	var flagged []string
	if m.Type != TypeSystem && in.Text != nil {
		v, err := modrules.Check(ctx, ct.Config.Blocklists, text)
		if err != nil {
			return nil, err
		}
		text, flagged = v.Text, v.Flagged
	}
	attachments := m.Attachments.Raw
	if in.Attachments != nil {
		sender := ids.UserID("")
		if m.UserID != nil {
			sender = ids.UserID(*m.UserID)
		}
		if attachments, err = checkAttachments(ctx, appID, ch, sender, c.Server || sender != c.UserID, *in.Attachments); err != nil {
			return nil, err
		}
	}
	view, err := policyView(ctx, keys, ch)
	if err != nil {
		return nil, err
	}
	editor := ids.UserID("")
	if m.UserID != nil {
		editor = ids.UserID(*m.UserID)
	}
	if err := checkNameGuard(ctx, appID, view, editor, in.ConfirmNameGuard, append([]string{text}, attachmentNames(ctx, appID, attachments)...)...); err != nil {
		return nil, err
	}
	var seq int64
	var revision int
	storedText, storedCustom := text, custom.Raw
	if ch.Record {
		storedText, storedCustom = "", []byte("{}")
	}
	err = drel.MustFromContext(ctx).QueryRow(ctx, `
		UPDATE messages SET text = $3, custom = $4, attachments = $5, revision = revision + 1, current_revision = current_revision + 1,
			updated_at = now(),
			preview = CASE WHEN preview->>'url' IS DISTINCT FROM $6 THEN NULL ELSE preview END
		WHERE app_id = $1 AND id = $2 RETURNING seq, current_revision`, appID, id, storedText, storedCustom, attachments, FirstURL(text)).
		Scan(&seq, &revision)
	if err != nil {
		return nil, fmt.Errorf("edit message: %w", err)
	}
	if ch.Record {
		// The revision is encrypted with the key of the original author (Appendix E).
		actor, err := person(ctx, keys, appID, ch, actingUser(c))
		if err != nil {
			return nil, err
		}
		names, err := displayNames(ctx, keys, appID, attachments)
		if err != nil {
			return nil, err
		}
		mid := m.ID()
		if _, err := records.Append(ctx, keys, appID, m.CID, records.Row{Kind: records.MessageRevised, Subject: actor, KeyOwner: *m.SubjectID,
			MessageID: &mid, Revision: revision, Data: map[string]any{"message_id": mid.String(), "revision": revision,
				"attachment_ids": attachmentIDs(attachments)},
			Content: records.Content{Text: text, Names: names, Custom: custom.Raw}}); err != nil {
			return nil, err
		}
		if ct.Config.Features.Search {
			if err := records.Index(ctx, appID, m.CID, mid, *m.SubjectID, text); err != nil {
				return nil, err
			}
		}
	}
	if _, err := events.Append(ctx, events.Event{AppID: appID, CID: m.CID, Seq: seq, Kind: events.MessageUpdated,
		Refs: map[string]string{"message_id": id.String()}, MembersVersion: ch.MembersVersion}); err != nil {
		return nil, err
	}
	out, err := Get(ctx, appID, id)
	if err != nil {
		return nil, err
	}
	return out, fileFlags(ctx, in.Flag, out, flagged)
}

// Delete deletes a message: soft for clients; hard (row removed) only for a server token on a standard channel.
func Delete(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, c Caller, id uuid.UUID, hard bool) (*Message, error) {
	m, err := Get(ctx, appID, id)
	if err != nil {
		return nil, err
	}
	ch, err := channels.Get(ctx, appID, ids.CID(m.CID))
	if err != nil {
		return nil, err
	}
	if hard && ch.Record {
		return nil, fmt.Errorf("%w: use a delete without hard; the record keeps the message for auditors", ErrRecordChannel)
	}
	if hard && !c.Server {
		return nil, fmt.Errorf("%w: hard delete needs a server token", ErrForbidden)
	}
	if !c.Server {
		action := channeltypes.DeleteAnyMessage
		if m.UserID != nil && *m.UserID == string(c.UserID) {
			action = channeltypes.DeleteOwnMessage
		}
		if _, err := Authorize(ctx, appID, ch, c, action); err != nil {
			if action == channeltypes.DeleteAnyMessage || !errors.Is(err, ErrForbidden) {
				return nil, err
			}
			if _, err2 := Authorize(ctx, appID, ch, c, channeltypes.DeleteAnyMessage); err2 != nil {
				return nil, err
			}
		}
	}
	tx := drel.MustFromContext(ctx)
	if hard {
		if _, err := tx.Exec(ctx, `DELETE FROM messages WHERE app_id = $1 AND id = $2`, appID, id); err != nil {
			return nil, fmt.Errorf("delete message: %w", err)
		}
	} else if m.Type != TypeDeleted {
		if _, err := tx.Exec(ctx, `UPDATE messages SET type = 'deleted', deleted_at = now(), updated_at = now() WHERE app_id = $1 AND id = $2`,
			appID, id); err != nil {
			return nil, fmt.Errorf("delete message: %w", err)
		}
		if ch.Record {
			// The content stays in the record log for auditors until erasure (§10.2).
			actor, err := person(ctx, keys, appID, ch, actingUser(c))
			if err != nil {
				return nil, err
			}
			if _, err := records.Append(ctx, keys, appID, m.CID, records.Row{Kind: records.MessageRetracted, Subject: actor, MessageID: &id,
				Data: map[string]any{"message_id": id.String(), "reason": "deleted"}}); err != nil {
				return nil, err
			}
			if err := records.Unindex(ctx, appID, id); err != nil {
				return nil, err
			}
		}
	} else {
		return m, nil
	}
	refs := map[string]string{"message_id": id.String()}
	if hard {
		refs["hard"] = "true"
	}
	if _, err := events.Append(ctx, events.Event{AppID: appID, CID: m.CID, Seq: m.Seq, Kind: events.MessageDeleted,
		Refs: refs, MembersVersion: ch.MembersVersion}); err != nil {
		return nil, err
	}
	if hard {
		m.Type = TypeDeleted
		return m, nil
	}
	return Get(ctx, appID, id)
}

// Truncate removes every message of a standard channel (§7.1).
func Truncate(ctx context.Context, appID uuid.UUID, cid ids.CID) error {
	ch, err := channels.Get(ctx, appID, cid)
	if err != nil {
		return err
	}
	if ch.Record {
		return fmt.Errorf("%w: truncate", ErrRecordChannel)
	}
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM channels WHERE app_id = $1 AND cid = $2 FOR UPDATE`, appID, string(cid)); err != nil {
		return fmt.Errorf("lock channel: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM messages WHERE app_id = $1 AND cid = $2`, appID, string(cid)); err != nil {
		return fmt.Errorf("truncate: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE channel_members SET unread_count = 0, unread_mentions = 0, last_read_seq = $3
		WHERE app_id = $1 AND cid = $2`, appID, string(cid), ch.LastSeq); err != nil {
		return fmt.Errorf("truncate: %w", err)
	}
	_, err = events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: events.ChannelTruncated,
		Refs: map[string]string{"last_seq": channels.FormatSeq(ch.LastSeq)}, MembersVersion: ch.MembersVersion})
	return err
}

// Item is one history entry: a message, or a seq that the viewer may not see (seq.skip).
type Item struct {
	Seq     int64
	Message *Message // nil for seq.skip
}

// Page selects a history range (§7.2). At most one of Before, After and Around is set.
type Page struct {
	Before, After, Around int64
	Limit                 int
}

// History returns one page of channel history, newest first. Thread replies that are not shown in the channel
// are left out; every other seq in the range without a visible row is a seq.skip item.
func History(ctx context.Context, appID uuid.UUID, ch *channels.Channel, p Page, visible func(*Message) bool) ([]Item, error) {
	if p.Limit == 0 {
		p.Limit = 50
	}
	if p.Limit < 1 || p.Limit > MaxHistoryLimit {
		return nil, invalid("limit must be 1 to %d", MaxHistoryLimit)
	}
	set := 0
	for _, v := range []int64{p.Before, p.After, p.Around} {
		if v != 0 {
			set++
		}
	}
	if set > 1 {
		return nil, invalid("use only one of before, after and around")
	}
	last := ch.LastSeq
	var lo, hi int64
	switch {
	case p.Before > 0:
		hi = min(p.Before-1, last)
		lo = hi - int64(p.Limit) + 1
	case p.After > 0:
		lo = p.After + 1
		hi = min(lo+int64(p.Limit)-1, last)
	case p.Around > 0:
		lo = p.Around - int64(p.Limit)/2
		hi = min(lo+int64(p.Limit)-1, last)
	default:
		hi = last
		lo = hi - int64(p.Limit) + 1
	}
	lo = max(lo, 1)
	if hi < lo {
		return []Item{}, nil
	}
	rows, err := drel.NewTxRepository(drel.MustFromContext(ctx), MessageMeta).AsNoTracking().
		Where(drel.And(Messages.AppID.Eq(appID), Messages.CID.Eq(ch.ID().CID), Messages.Seq.Between(lo, hi))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("history: %w", err)
	}
	if err := hydrate(ctx, appID, rows...); err != nil {
		return nil, err
	}
	bySeq := make(map[int64]*Message, len(rows))
	for _, r := range rows {
		bySeq[r.Seq] = r
	}
	out := make([]Item, 0, hi-lo+1)
	for s := hi; s >= lo; s-- {
		m := bySeq[s]
		switch {
		case m != nil && m.ParentID != nil && !m.ShowInChannel && (visible == nil || visible(m)):
			continue // a thread reply: in the thread, not in the channel
		case m != nil && (visible == nil || visible(m)):
			out = append(out, Item{Seq: s, Message: m})
		default:
			out = append(out, Item{Seq: s})
		}
	}
	return out, nil
}

// Replies returns the replies of a thread in order, at most limit after the seq after.
func Replies(ctx context.Context, appID uuid.UUID, parent *Message, after int64, limit int) ([]*Message, error) {
	if limit < 1 || limit > MaxHistoryLimit {
		return nil, invalid("limit must be 1 to %d", MaxHistoryLimit)
	}
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), MessageMeta).AsNoTracking().
		Where(drel.And(Messages.AppID.Eq(appID), Messages.CID.Eq(parent.CID), Messages.ParentID.Eq(ptr(parent.ID())), Messages.Seq.GT(after))).
		OrderBy(Messages.Seq.Asc()).Take(limit).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("replies: %w", err)
	}
	return list, hydrate(ctx, appID, list...)
}

// LastVisible returns the newest message of a channel that the filter allows, or nil.
func LastVisible(ctx context.Context, appID uuid.UUID, cid string, visible func(*Message) bool) (*Message, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT id FROM messages WHERE app_id = $1 AND cid = $2
		AND (parent_id IS NULL OR show_in_channel) ORDER BY seq DESC LIMIT 20`, appID, cid)
	if err != nil {
		return nil, fmt.Errorf("last message: %w", err)
	}
	var idsList []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		idsList = append(idsList, id)
	}
	rows.Close()
	for _, id := range idsList {
		m, err := Get(ctx, appID, id)
		if err != nil {
			return nil, err
		}
		if visible == nil || visible(m) {
			return m, nil
		}
	}
	return nil, nil
}

// LastMany returns the last message in the channel view of each channel among cids, for a viewer who sees every
// message (LastVisible with a nil filter), in one query.
func LastMany(ctx context.Context, appID uuid.UUID, cids []string) (map[string]*Message, error) {
	out := map[string]*Message{}
	if len(cids) == 0 {
		return out, nil
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT c.cid, m.id FROM unnest($2::text[]) c(cid)
		CROSS JOIN LATERAL (SELECT id FROM messages WHERE app_id = $1 AND cid = c.cid AND (parent_id IS NULL OR show_in_channel)
			ORDER BY seq DESC LIMIT 1) m`, appID, cids)
	if err != nil {
		return nil, fmt.Errorf("last messages: %w", err)
	}
	byID := map[uuid.UUID]string{}
	var idList []uuid.UUID
	for rows.Next() {
		var cid string
		var id uuid.UUID
		if err := rows.Scan(&cid, &id); err != nil {
			rows.Close()
			return nil, err
		}
		byID[id] = cid
		idList = append(idList, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	found, err := GetMany(ctx, appID, idList)
	if err != nil {
		return nil, err
	}
	for id, m := range found {
		out[byID[id]] = m
	}
	return out, nil
}

// MarkRead sets a member's read position (§7.3). seq 0 means the latest. visible is the viewer's filter (nil: all).
// It returns the new read seq.
func MarkRead(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, userID ids.UserID, seq int64, visible func(*Message) bool) (int64, error) {
	ch, err := channels.Get(ctx, appID, cid)
	if err != nil {
		return 0, err
	}
	if _, err := channels.GetMember(ctx, appID, cid, userID); err != nil {
		return 0, err
	}
	tx := drel.MustFromContext(ctx)
	if seq <= 0 || seq >= ch.LastSeq {
		seq = ch.LastSeq
		if _, err := tx.Exec(ctx, `UPDATE channel_members SET last_read_seq = GREATEST(last_read_seq, $4), last_read_at = now(),
			unread_count = 0, unread_mentions = 0, updated_at = now()
			WHERE app_id = $1 AND cid = $2 AND user_id = $3`, appID, string(cid), string(userID), seq); err != nil {
			return 0, fmt.Errorf("mark read: %w", err)
		}
	} else {
		// A read to an earlier seq recounts the visible messages above it, capped at 1,000.
		list, err := drel.NewTxRepository(tx, MessageMeta).AsNoTracking().
			Where(drel.And(Messages.AppID.Eq(appID), Messages.CID.Eq(string(cid)), Messages.Seq.GT(seq), Messages.Silent.Eq(false),
				Messages.Type.NEQ(TypeDeleted))).
			OrderBy(Messages.Seq.Asc()).Take(1000).All(ctx)
		if err != nil {
			return 0, fmt.Errorf("recount unread: %w", err)
		}
		if err := hydrate(ctx, appID, list...); err != nil {
			return 0, err
		}
		var unread, mentions int
		for _, m := range list {
			if (m.UserID != nil && *m.UserID == string(userID)) || (m.ParentID != nil && !m.ShowInChannel) {
				continue
			}
			if visible != nil && !visible(m) {
				continue
			}
			unread++
			if slices.Contains(m.Mentions, string(userID)) {
				mentions++
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE channel_members SET last_read_seq = $4, last_read_at = now(),
			unread_count = $5, unread_mentions = $6, updated_at = now()
			WHERE app_id = $1 AND cid = $2 AND user_id = $3`, appID, string(cid), string(userID), seq, unread, mentions); err != nil {
			return 0, fmt.Errorf("mark read: %w", err)
		}
	}
	who, err := person(ctx, keys, appID, ch, userID)
	if err != nil {
		return 0, err
	}
	if _, err := events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: events.MessageRead, MembersVersion: ch.MembersVersion,
		Refs: map[string]string{"user": who, "last_read_seq": channels.FormatSeq(seq)}}); err != nil {
		return 0, err
	}
	return seq, nil
}

// UnreadTotal is the sum of unread_count over channels that are not muted, capped at 999 (§7.3).
func UnreadTotal(ctx context.Context, appID uuid.UUID, userID ids.UserID) (total, channelsWithUnread int, err error) {
	err = drel.MustFromContext(ctx).QueryRow(ctx, `
		SELECT LEAST(coalesce(sum(m.unread_count), 0), 999)::int, count(*) FILTER (WHERE m.unread_count > 0)::int
		FROM channel_members m JOIN channels c ON c.app_id = m.app_id AND c.cid = m.cid AND c.deleted_at IS NULL
		WHERE m.app_id = $1 AND m.user_id = $2 AND m.left_at IS NULL AND (m.muted_until IS NULL OR m.muted_until < now())`,
		appID, string(userID)).Scan(&total, &channelsWithUnread)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	return total, channelsWithUnread, err
}
