// Package channels holds channels and their members.
package channels

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/users"
)

// Channel roles (§6.3).
const (
	RoleMember    = "member"
	RoleModerator = "moderator"
	RoleOwner     = "owner"
)

// Errors of the channels feature.
var (
	ErrNotFound        = errors.New("channel not found")
	ErrNotMember       = errors.New("not a member of the channel")
	ErrInvalid         = errors.New("invalid channel request")
	ErrTooManyMembers  = errors.New("the channel has the most members its type allows")
	ErrDistinctRefused = errors.New("this channel type does not allow distinct channels")
	ErrFrozen          = errors.New("the channel is frozen")
	ErrUnknownUser     = errors.New("a member does not exist")
	ErrPartyRequired   = errors.New("a member of a policy channel needs a party, and the policy has no default party")
	ErrUnknownParty    = errors.New("the policy of the channel does not define this party")
	ErrNoPolicy        = errors.New("the channel has no disclosure policy")
	ErrHeld            = errors.New("the channel is under legal hold")
)

// DecreaseError lists why a change would show a member, or the channel, at a lower level to someone (§9.3, §9.4).
type DecreaseError = disclosure.InvalidError

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// MemberInput adds one member.
type MemberInput struct {
	UserID      ids.UserID
	ChannelRole string
	Party       string
}

// CreateInput creates a channel by type and ID, or a distinct channel by its members when ID is empty.
type CreateInput struct {
	Type      string
	ID        string
	Name      string
	Image     string
	Custom    json.RawMessage
	Members   []MemberInput
	CreatedBy ids.UserID // empty for a server call
}

// CID returns the channel ID in "<type>:<id>" form.
func (c *Channel) CID() ids.CID { return ids.CID(c.ID().CID) }

// Created reports what Create did.
type Created struct {
	Channel *Channel
	New     bool
}

// DistinctHash returns the keyed hash of a member set (REQ-DSC-017: never an unkeyed hash).
func DistinctHash(key []byte, typ string, members []ids.UserID) string {
	list := make([]string, 0, len(members))
	for _, m := range members {
		list = append(list, string(m))
	}
	slices.Sort(list)
	list = slices.Compact(list)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(typ))
	for _, m := range list {
		mac.Write([]byte{0})
		mac.Write([]byte(m))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// Create makes a channel, or returns the existing one with the same ID or the same distinct member set.
func Create(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, in CreateInput) (*Created, error) {
	ct, err := channeltypes.Get(ctx, appID, in.Type)
	if err != nil {
		return nil, err
	}
	if utf8.RuneCountInString(in.Name) > 255 || len(in.Image) > 2048 {
		return nil, invalid("name is at most 255 characters and image at most 2048 bytes")
	}
	if err := users.ValidateCustom(in.Custom); err != nil {
		return nil, invalid("custom must be a JSON object of at most 5 KB")
	}
	memberIDs := make([]ids.UserID, 0, len(in.Members)+1)
	for _, m := range in.Members {
		memberIDs = append(memberIDs, m.UserID)
	}
	var distinct *string
	channelID := in.ID
	if channelID == "" {
		if !ct.Config.DistinctAllowed || ct.PolicyTemplateID != nil {
			return nil, ErrDistinctRefused
		}
		set := slices.Clone(memberIDs)
		if in.CreatedBy != "" && !slices.Contains(set, in.CreatedBy) {
			set = append(set, in.CreatedBy)
			in.Members = append(in.Members, MemberInput{UserID: in.CreatedBy})
		}
		if len(dedupe(set)) < 2 {
			return nil, invalid("a distinct channel needs at least two members")
		}
		key, err := keys.Derive(ctx, appID, "distinct_hash")
		if err != nil {
			return nil, err
		}
		h := DistinctHash(key, in.Type, set)
		distinct = &h
		channelID = "dm_" + h[:32]
		if existing, err := byDistinct(ctx, appID, h); err == nil {
			return &Created{Channel: existing}, nil
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	cid, err := ids.NewCID(in.Type, channelID)
	if err != nil {
		return nil, invalid("id must have 1 to 64 characters of a-z, A-Z, 0-9, _ and -")
	}
	if existing, err := Get(ctx, appID, cid); err == nil {
		return &Created{Channel: existing}, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	members := dedupeMembers(in.Members)
	if len(members) > ct.Config.MaxMembers {
		return nil, ErrTooManyMembers
	}
	if err := requireUsers(ctx, appID, members); err != nil {
		return nil, err
	}
	// A policy channel copies the latest version of its template (the snapshot, D-04) and starts at the first stage.
	var versionID *uuid.UUID
	snapshot, stage, versionNo := []byte("null"), "", 0
	if ct.PolicyTemplateID != nil {
		tv, err := disclosure.GetVersion(ctx, appID, *ct.PolicyTemplateID, 0)
		if err != nil {
			return nil, fmt.Errorf("load the policy of channel type %s: %w", ct.ID().Name, err)
		}
		id := tv.Version.VersionID
		versionID, snapshot, stage, versionNo = &id, tv.Version.Definition.Raw, tv.Definition.Stages[0], tv.Version.ID().Version
	}
	tx := drel.MustFromContext(ctx)
	var inserted bool
	err = tx.QueryRow(ctx, `
		INSERT INTO channels (app_id, cid, type, channel_id, name, image, custom, created_by, distinct_hash,
			member_count, members_version, last_seq, frozen, record, policy_version_id, policy_snapshot, policy_stage, legal_hold, slow_mode_s)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 0, 0, 0, false, $10, $12, $13, $14, false, $11)
		ON CONFLICT DO NOTHING RETURNING true`,
		appID, string(cid), in.Type, channelID, in.Name, in.Image, db.JSON{Raw: in.Custom}.Object().Raw, string(in.CreatedBy),
		distinct, ct.Record, ct.Config.SlowModeDefaultS, versionID, snapshot, stage).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		// Another transaction created it first.
		ch, err := Get(ctx, appID, cid)
		if err != nil && distinct != nil {
			ch, err = byDistinct(ctx, appID, *distinct)
		}
		if err != nil {
			return nil, err
		}
		return &Created{Channel: ch}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("create channel: %w", err)
	}
	ch, err := lock(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	rec := newRecorder(ctx, keys, appID, ch)
	creator, err := rec.ref(in.CreatedBy)
	if err != nil {
		return nil, err
	}
	if err := rec.append(records.Row{Kind: records.ChannelOpened, Subject: creator,
		Data: map[string]any{"type": in.Type, "policy_version": versionNo, "stage": stage}}); err != nil {
		return nil, err
	}
	if _, err := events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: events.ChannelCreated,
		Refs: map[string]string{"actor": creator}}); err != nil {
		return nil, err
	}
	for i := range members {
		if members[i].ChannelRole == "" {
			members[i].ChannelRole = RoleMember
			if members[i].UserID == in.CreatedBy {
				members[i].ChannelRole = RoleOwner
			}
		}
	}
	if err := addMembers(ctx, keys, appID, ch, members, in.CreatedBy); err != nil {
		return nil, err
	}
	ch, err = Get(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	return &Created{Channel: ch, New: true}, nil
}

func dedupe(list []ids.UserID) []ids.UserID {
	out := slices.Clone(list)
	slices.Sort(out)
	return slices.Compact(out)
}

func dedupeMembers(in []MemberInput) []MemberInput {
	seen := map[ids.UserID]bool{}
	out := make([]MemberInput, 0, len(in))
	for _, m := range in {
		if !seen[m.UserID] {
			seen[m.UserID] = true
			out = append(out, m)
		}
	}
	return out
}

func requireUsers(ctx context.Context, appID uuid.UUID, members []MemberInput) error {
	list := make([]ids.UserID, 0, len(members))
	for _, m := range members {
		if !slices.Contains([]string{"", RoleMember, RoleModerator, RoleOwner}, m.ChannelRole) {
			return invalid("channel_role must be member, moderator or owner")
		}
		list = append(list, m.UserID)
	}
	if len(list) == 0 {
		return nil
	}
	found, err := users.GetMany(ctx, appID, list)
	if err != nil {
		return err
	}
	for _, id := range list {
		if found[id] == nil {
			return fmt.Errorf("%w: %s", ErrUnknownUser, id)
		}
	}
	return nil
}

func byDistinct(ctx context.Context, appID uuid.UUID, hash string) (*Channel, error) {
	ch, err := drel.NewTxRepository(drel.MustFromContext(ctx), ChannelMeta).AsNoTracking().
		Where(drel.And(Channels.AppID.Eq(appID), Channels.DistinctHash.Eq(&hash), Channels.DeletedAt.IsNull())).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load channel: %w", err)
	}
	if ch == nil {
		return nil, ErrNotFound
	}
	return ch, nil
}

// Get returns a channel that is not deleted.
func Get(ctx context.Context, appID uuid.UUID, cid ids.CID) (*Channel, error) {
	ch, err := drel.NewTxRepository(drel.MustFromContext(ctx), ChannelMeta).AsNoTracking().
		Where(drel.And(Channels.AppID.Eq(appID), Channels.CID.Eq(string(cid)), Channels.DeletedAt.IsNull())).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load channel: %w", err)
	}
	if ch == nil {
		return nil, ErrNotFound
	}
	return ch, nil
}

// GetMany returns the channels among cids that exist, keyed by CID.
func GetMany(ctx context.Context, appID uuid.UUID, cids []string) (map[string]*Channel, error) {
	rows, err := drel.NewTxRepository(drel.MustFromContext(ctx), ChannelMeta).AsNoTracking().
		Where(drel.And(Channels.AppID.Eq(appID), Channels.CID.In(cids...), Channels.DeletedAt.IsNull())).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load channels: %w", err)
	}
	out := make(map[string]*Channel, len(rows))
	for _, r := range rows {
		out[r.ID().CID] = r
	}
	return out, nil
}

// lock reads a channel with a row lock (the lock orders sends and member changes).
func lock(ctx context.Context, appID uuid.UUID, cid ids.CID) (*Channel, error) {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `SELECT 1 FROM channels WHERE app_id = $1 AND cid = $2 AND deleted_at IS NULL FOR UPDATE`, appID, string(cid))
	if err != nil {
		return nil, fmt.Errorf("lock channel: %w", err)
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	return Get(ctx, appID, cid)
}

// NextSeq increments the channel sequence under its row lock and returns the new seq (D-08).
func NextSeq(ctx context.Context, appID uuid.UUID, cid ids.CID) (int64, *Channel, error) {
	var seq int64
	err := drel.MustFromContext(ctx).QueryRow(ctx, `
		UPDATE channels SET last_seq = last_seq + 1, last_message_at = now(), updated_at = now()
		WHERE app_id = $1 AND cid = $2 AND deleted_at IS NULL RETURNING last_seq`, appID, string(cid)).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, ErrNotFound
	}
	if err != nil {
		return 0, nil, fmt.Errorf("next seq: %w", err)
	}
	ch, err := Get(ctx, appID, cid)
	return seq, ch, err
}

// GetMember returns the active membership of a user, or ErrNotMember.
func GetMember(ctx context.Context, appID uuid.UUID, cid ids.CID, userID ids.UserID) (*Member, error) {
	m, err := drel.NewTxRepository(drel.MustFromContext(ctx), MemberMeta).AsNoTracking().
		Where(drel.And(Members.AppID.Eq(appID), Members.CID.Eq(string(cid)), Members.UserID.Eq(string(userID)), Members.LeftAt.IsNull())).
		FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load member: %w", err)
	}
	if m == nil {
		return nil, ErrNotMember
	}
	return m, nil
}

// ListMembers returns the active members of a channel in join order, at most limit (0 = all).
func ListMembers(ctx context.Context, appID uuid.UUID, cid ids.CID, limit int) ([]*Member, error) {
	q := drel.NewTxRepository(drel.MustFromContext(ctx), MemberMeta).AsNoTracking().
		Where(drel.And(Members.AppID.Eq(appID), Members.CID.Eq(string(cid)), Members.LeftAt.IsNull())).
		OrderBy(Members.JoinedAt.Asc(), Members.UserID.Asc())
	if limit > 0 {
		q = q.Take(limit)
	}
	list, err := q.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	return list, nil
}

// ListMembersMany returns the active members of each channel among cids in join order, at most limit per channel
// (0 = all), in one query.
func ListMembersMany(ctx context.Context, appID uuid.UUID, cids []string, limit int) (map[string][]*Member, error) {
	out := map[string][]*Member{}
	if len(cids) == 0 {
		return out, nil
	}
	cond := drel.And(Members.AppID.Eq(appID), Members.CID.In(cids...), Members.LeftAt.IsNull())
	if limit > 0 {
		cond = drel.And(cond, drel.Raw(`(cid, user_id) IN (SELECT cid, user_id FROM (SELECT cid, user_id,
			row_number() OVER (PARTITION BY cid ORDER BY joined_at, user_id) AS n FROM channel_members
			WHERE app_id = ? AND cid = ANY(?) AND left_at IS NULL) r WHERE n <= ?)`, appID, cids, limit))
	}
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), MemberMeta).AsNoTracking().Where(cond).
		OrderBy(Members.CID.Asc(), Members.JoinedAt.Asc(), Members.UserID.Asc()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	for _, m := range list {
		out[m.ID().CID] = append(out[m.ID().CID], m)
	}
	return out, nil
}

// GetMemberships returns the active memberships of one user among cids, keyed by CID.
func GetMemberships(ctx context.Context, appID uuid.UUID, cids []string, userID ids.UserID) (map[string]*Member, error) {
	out := map[string]*Member{}
	if len(cids) == 0 {
		return out, nil
	}
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), MemberMeta).AsNoTracking().
		Where(drel.And(Members.AppID.Eq(appID), Members.CID.In(cids...), Members.UserID.Eq(string(userID)), Members.LeftAt.IsNull())).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load members: %w", err)
	}
	for _, m := range list {
		out[m.ID().CID] = m
	}
	return out, nil
}

// AddMembers adds users to a channel, or brings back members who left.
func AddMembers(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, in []MemberInput, actor ids.UserID) (*Channel, error) {
	ch, err := lock(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	in = dedupeMembers(in)
	if err := requireUsers(ctx, appID, in); err != nil {
		return nil, err
	}
	for i := range in {
		if in[i].ChannelRole == "" {
			in[i].ChannelRole = RoleMember
		}
	}
	if err := addMembers(ctx, keys, appID, ch, in, actor); err != nil {
		return nil, err
	}
	return Get(ctx, appID, cid)
}

func addMembers(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, ch *Channel, in []MemberInput, actor ids.UserID) error {
	ct, err := channeltypes.Get(ctx, appID, ch.Type)
	if err != nil {
		return err
	}
	tx := drel.MustFromContext(ctx)
	def, err := ch.Policy()
	if err != nil {
		return err
	}
	rec := newRecorder(ctx, keys, appID, ch)
	actorRef, err := rec.ref(actor)
	if err != nil {
		return err
	}
	type addedMember struct {
		MemberInput
		ref   string
		alias int
	}
	var added []addedMember
	for _, m := range in {
		alias := 0
		who, err := rec.ref(m.UserID)
		if err != nil {
			return err
		}
		if def != nil {
			if m.Party, alias, err = joinParty(ctx, appID, ch, def, m, who); err != nil {
				return err
			}
			if m.Party == "" {
				continue // already an active member
			}
		} else {
			m.Party = ""
		}
		var inserted bool
		err = tx.QueryRow(ctx, `
			INSERT INTO channel_members (app_id, cid, user_id, channel_role, party, alias_no, joined_at, last_read_seq, last_visible_seq)
			VALUES ($1, $2, $3, $4, $5, $7, now(), $6, 0)
			ON CONFLICT (app_id, cid, user_id) DO UPDATE SET
				left_at = NULL, joined_at = now(), channel_role = EXCLUDED.channel_role, hidden = false,
				party = EXCLUDED.party, alias_no = EXCLUDED.alias_no,
				last_read_seq = EXCLUDED.last_read_seq, unread_count = 0, unread_mentions = 0, updated_at = now()
			WHERE channel_members.left_at IS NOT NULL
			RETURNING true`,
			appID, ch.ID().CID, string(m.UserID), m.ChannelRole, m.Party, ch.LastSeq, alias).Scan(&inserted)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // already an active member
		}
		if err != nil {
			return fmt.Errorf("add member: %w", err)
		}
		if def != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO party_history (app_id, cid, user_id, party, alias_no) VALUES ($1, $2, $3, $4, $5)`,
				appID, ch.ID().CID, who, m.Party, alias); err != nil {
				return fmt.Errorf("write party history: %w", err)
			}
		}
		added = append(added, addedMember{MemberInput: m, ref: who, alias: alias})
	}
	if len(added) == 0 {
		return nil
	}
	var count int
	var version int64
	err = tx.QueryRow(ctx, `
		UPDATE channels SET members_version = members_version + 1, updated_at = now(),
			member_count = (SELECT count(*) FROM channel_members WHERE app_id = $1 AND cid = $2 AND left_at IS NULL)
		WHERE app_id = $1 AND cid = $2 RETURNING member_count, members_version`, appID, ch.ID().CID).Scan(&count, &version)
	if err != nil {
		return fmt.Errorf("count members: %w", err)
	}
	if count > ct.Config.MaxMembers {
		return ErrTooManyMembers
	}
	for _, m := range added {
		if err := rec.append(records.Row{Kind: records.MemberJoined, Subject: actorRef, Target: m.ref,
			Data: map[string]any{"channel_role": m.ChannelRole}}); err != nil {
			return err
		}
		if m.Party != "" {
			if err := rec.append(records.Row{Kind: records.PartyAssigned, Subject: actorRef, Target: m.ref,
				Data: map[string]any{"party": m.Party, "alias_no": m.alias}}); err != nil {
				return err
			}
		}
		if _, err := events.Append(ctx, events.Event{AppID: appID, CID: ch.ID().CID, Kind: events.MemberAdded, MembersVersion: version,
			Refs: map[string]string{"member": m.ref, "actor": actorRef}}); err != nil {
			return err
		}
	}
	return nil
}

// RemoveMembers removes users from a channel.
func RemoveMembers(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, list []ids.UserID, actor ids.UserID) (*Channel, error) {
	ch, err := lock(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	rec := newRecorder(ctx, keys, appID, ch)
	actorRef, err := rec.ref(actor)
	if err != nil {
		return nil, err
	}
	tx := drel.MustFromContext(ctx)
	var removed []string
	for _, u := range dedupe(list) {
		n, err := tx.Exec(ctx, `UPDATE channel_members SET left_at = now(), updated_at = now()
			WHERE app_id = $1 AND cid = $2 AND user_id = $3 AND left_at IS NULL`, appID, ch.ID().CID, string(u))
		if err != nil {
			return nil, fmt.Errorf("remove member: %w", err)
		}
		if n > 0 {
			who, err := rec.ref(u)
			if err != nil {
				return nil, err
			}
			removed = append(removed, who)
			if _, err := tx.Exec(ctx, `UPDATE party_history SET "to" = now() WHERE app_id = $1 AND cid = $2 AND user_id = $3 AND "to" IS NULL`,
				appID, ch.ID().CID, who); err != nil {
				return nil, fmt.Errorf("close party history: %w", err)
			}
		}
	}
	if len(removed) == 0 {
		return ch, nil
	}
	version, err := bumpMembers(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	for _, who := range removed {
		if err := rec.append(records.Row{Kind: records.MemberLeft, Subject: actorRef, Target: who}); err != nil {
			return nil, err
		}
		if _, err := events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: events.MemberRemoved, MembersVersion: version,
			Refs: map[string]string{"member": who, "actor": actorRef}}); err != nil {
			return nil, err
		}
	}
	return Get(ctx, appID, cid)
}

func bumpMembers(ctx context.Context, appID uuid.UUID, cid ids.CID) (int64, error) {
	var version int64
	err := drel.MustFromContext(ctx).QueryRow(ctx, `
		UPDATE channels SET members_version = members_version + 1, updated_at = now(),
			member_count = (SELECT count(*) FROM channel_members WHERE app_id = $1 AND cid = $2 AND left_at IS NULL)
		WHERE app_id = $1 AND cid = $2 RETURNING members_version`, appID, string(cid)).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("update members version: %w", err)
	}
	return version, nil
}

// SetRole changes the channel role of a member.
func SetRole(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, userID ids.UserID, role string, actor ids.UserID) (*Member, error) {
	if !slices.Contains([]string{RoleMember, RoleModerator, RoleOwner}, role) {
		return nil, invalid("channel_role must be member, moderator or owner")
	}
	ch, err := lock(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	rec := newRecorder(ctx, keys, appID, ch)
	n, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channel_members SET channel_role = $4, updated_at = now()
		WHERE app_id = $1 AND cid = $2 AND user_id = $3 AND left_at IS NULL`, appID, string(cid), string(userID), role)
	if err != nil {
		return nil, fmt.Errorf("set role: %w", err)
	}
	if n == 0 {
		return nil, ErrNotMember
	}
	version, err := bumpMembers(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	who, err := rec.ref(userID)
	if err != nil {
		return nil, err
	}
	actorRef, err := rec.ref(actor)
	if err != nil {
		return nil, err
	}
	if _, err := events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: events.MemberUpdated, MembersVersion: version,
		Refs: map[string]string{"member": who, "actor": actorRef}}); err != nil {
		return nil, err
	}
	return GetMember(ctx, appID, cid, userID)
}

// Patch changes channel fields. Nil fields stay as they are.
type Patch struct {
	Name   *string
	Image  *string
	Custom json.RawMessage
	Frozen *bool
	// SlowModeS sets the slow mode cooldown in seconds; 0 turns it off (§14).
	SlowModeS *int
}

// Update changes channel fields and sends channel.updated.
func Update(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, p Patch, actor ids.UserID) (*Channel, error) {
	locked, err := lock(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	actorRef, err := newRecorder(ctx, keys, appID, locked).ref(actor)
	if err != nil {
		return nil, err
	}
	ch, err := drel.NewTxRepository(drel.MustFromContext(ctx), ChannelMeta).
		Where(drel.And(Channels.AppID.Eq(appID), Channels.CID.Eq(string(cid)))).First(ctx)
	if err != nil {
		return nil, fmt.Errorf("load channel: %w", err)
	}
	if p.Name != nil {
		if utf8.RuneCountInString(*p.Name) > 255 {
			return nil, invalid("name is at most 255 characters")
		}
		ch.Name = *p.Name
	}
	if p.Image != nil {
		ch.Image = *p.Image
	}
	if len(p.Custom) > 0 {
		if err := users.ValidateCustom(p.Custom); err != nil {
			return nil, invalid("custom must be a JSON object of at most 5 KB")
		}
		ch.Custom = db.JSON{Raw: p.Custom}.Object()
	}
	if p.Frozen != nil {
		ch.Frozen = *p.Frozen
	}
	if p.SlowModeS != nil {
		if *p.SlowModeS < 0 || *p.SlowModeS > MaxSlowModeS {
			return nil, invalid("slow_mode_s must be 0 to %d", MaxSlowModeS)
		}
		ch.SlowModeS = *p.SlowModeS
	}
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		return nil, fmt.Errorf("update channel: %w", err)
	}
	if _, err := events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: events.ChannelUpdated,
		Refs: map[string]string{"actor": actorRef}}); err != nil {
		return nil, err
	}
	return ch, nil
}

// SoftDelete hides a channel from every list and route.
func SoftDelete(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, actor ids.UserID) error {
	ch, err := lock(ctx, appID, cid)
	if err != nil {
		return err
	}
	if ch.LegalHold {
		return ErrHeld
	}
	actorRef, err := newRecorder(ctx, keys, appID, ch).ref(actor)
	if err != nil {
		return err
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channels SET deleted_at = now(), updated_at = now() WHERE app_id = $1 AND cid = $2`,
		appID, string(cid)); err != nil {
		return fmt.Errorf("delete channel: %w", err)
	}
	_, err = events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: events.ChannelDeleted, MembersVersion: ch.MembersVersion,
		Refs: map[string]string{"actor": actorRef}})
	return err
}

// SetHidden hides a channel for one member, or shows it again.
func SetHidden(ctx context.Context, appID uuid.UUID, cid ids.CID, userID ids.UserID, hidden bool) error {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channel_members SET hidden = $4, updated_at = now()
		WHERE app_id = $1 AND cid = $2 AND user_id = $3 AND left_at IS NULL AND hidden <> $4`, appID, string(cid), string(userID), hidden)
	if err != nil {
		return fmt.Errorf("hide channel: %w", err)
	}
	if n == 0 {
		return nil
	}
	kind := events.ChannelVisible
	if hidden {
		kind = events.ChannelHidden
	}
	_, err = events.Append(ctx, events.Event{AppID: appID, UserID: string(userID), Kind: kind, Refs: map[string]string{"cid": string(cid)}})
	return err
}

// HasChannelsOfType reports whether any channel (deleted ones included) uses a type.
func HasChannelsOfType(ctx context.Context, appID uuid.UUID, typ string) (bool, error) {
	var ok bool
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM channels WHERE app_id = $1 AND type = $2)`, appID, typ).Scan(&ok)
	return ok, err
}

// FormatSeq is the text form of a seq in refs.
func FormatSeq(seq int64) string { return strconv.FormatInt(seq, 10) }

// SplitCID returns the type and ID of a CID string.
func SplitCID(cid string) (string, string) {
	t, id, _ := strings.Cut(cid, ":")
	return t, id
}

// MutedForever is the muted_until value of a channel mute without an expiry.
var MutedForever = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// SetMuted mutes a channel for one member until a time, or unmutes it with nil (§7.5). A muted channel counts
// no unread and leaves the total.
func SetMuted(ctx context.Context, appID uuid.UUID, cid ids.CID, userID ids.UserID, until *time.Time) error {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channel_members SET muted_until = $4, updated_at = now()
		WHERE app_id = $1 AND cid = $2 AND user_id = $3 AND left_at IS NULL`, appID, string(cid), string(userID), until)
	if err != nil {
		return fmt.Errorf("mute channel: %w", err)
	}
	if n == 0 {
		return ErrNotMember
	}
	return nil
}

// MemberCIDs returns the channels among cids where the user is a member now.
func MemberCIDs(ctx context.Context, appID uuid.UUID, userID ids.UserID, cids []string) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT m.cid FROM channel_members m
		JOIN channels c ON c.app_id = m.app_id AND c.cid = m.cid AND c.deleted_at IS NULL
		WHERE m.app_id = $1 AND m.user_id = $2 AND m.cid = ANY($3) AND m.left_at IS NULL`, appID, string(userID), cids)
	if err != nil {
		return nil, fmt.Errorf("member channels: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			return nil, fmt.Errorf("member channels: %w", err)
		}
		out = append(out, cid)
	}
	return out, rows.Err()
}

// ReadCount returns the number of active members who have read up to seq.
func ReadCount(ctx context.Context, appID uuid.UUID, cid ids.CID, seq int64) (int, error) {
	var n int
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM channel_members WHERE app_id = $1 AND cid = $2
		AND left_at IS NULL AND last_read_seq >= $3`, appID, string(cid), seq).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count readers: %w", err)
	}
	return n, nil
}

// SetBanned bans a member from a channel until a time (nil lifts the ban) and sends user.banned or user.unbanned
// to the channel. A banned member gets no events of the channel and cannot write in it (§8.2, §14).
func SetBanned(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, userID ids.UserID, until *time.Time) error {
	ch, err := lock(ctx, appID, cid)
	if err != nil {
		return err
	}
	rec := newRecorder(ctx, keys, appID, ch)
	n, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channel_members SET banned_until = $4, updated_at = now()
		WHERE app_id = $1 AND cid = $2 AND user_id = $3 AND left_at IS NULL`, appID, string(cid), string(userID), until)
	if err != nil {
		return fmt.Errorf("set ban: %w", err)
	}
	if n == 0 {
		return ErrNotMember
	}
	version, err := bumpMembers(ctx, appID, cid)
	if err != nil {
		return err
	}
	who, err := rec.ref(userID)
	if err != nil {
		return err
	}
	kind, refs := events.UserUnbanned, map[string]string{"member": who}
	if until != nil {
		kind = events.UserBanned
		if !until.Equal(BannedForever) {
			refs["expires_at"] = until.UTC().Format(time.RFC3339)
		}
	}
	_, err = events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: kind, MembersVersion: version, Refs: refs})
	return err
}

// MaxSlowModeS is the longest slow mode cooldown.
const MaxSlowModeS = 3600

// BannedForever is the banned_until of a ban without an end.
var BannedForever = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
