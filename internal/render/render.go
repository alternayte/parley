// Package render turns stored rows into payloads for one viewer. Every user reference goes through the resolver.
package render

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/users"
)

// Viewer is who receives a payload. A server viewer sees every subject at full (D-20). A handles viewer is the
// customer's backend with disclosure handles: it sees every message, and every subject at most at alias
// (REQ-INT-007).
type Viewer struct {
	UserID  ids.UserID
	Server  bool
	Handles bool
}

// backend reports whether the viewer is the customer's backend (a server or a handles viewer).
func (v Viewer) backend() bool { return v.Server || v.Handles }

// Message is a message as a viewer sees it.
type Message struct {
	ID                 string                      `json:"id"`
	CID                string                      `json:"cid"`
	Seq                int64                       `json:"seq"`
	Type               string                      `json:"type"`
	Text               *string                     `json:"text" nullable:"true" doc:"Null when the record content of the message is erased"`
	Erased             bool                        `json:"erased,omitempty" doc:"Record channels: the author is erased and the content cannot be read"`
	User               *disclosure.ParticipantRef  `json:"user,omitempty"`
	Mentions           []disclosure.ParticipantRef `json:"mentioned_users"`
	ParentID           string                      `json:"parent_id,omitempty"`
	QuotedMessageID    string                      `json:"quoted_message_id,omitempty"`
	ShowInChannel      bool                        `json:"show_in_channel,omitempty"`
	Attachments        []Attachment                `json:"attachments"`
	Preview            *messages.Preview           `json:"preview,omitempty" doc:"The OpenGraph preview of the first URL, added after the send"`
	Custom             json.RawMessage             `json:"custom" parley:"opaque"`
	Silent             bool                        `json:"silent,omitempty"`
	ClientMsgID        string                      `json:"client_msg_id,omitempty"`
	Revision           int                         `json:"revision"`
	Audience           []string                    `json:"audience,omitempty" doc:"Policy channels: the parties that may see a restricted message"`
	ReplyCount         int                         `json:"reply_count"`
	ReactionCounts     map[string]int              `json:"reaction_counts"`
	OwnReactions       []string                    `json:"own_reactions" doc:"The reaction types of the viewer"`
	ThreadParticipants []disclosure.ParticipantRef `json:"thread_participants"`
	CreatedAt          time.Time                   `json:"created_at"`
	UpdatedAt          time.Time                   `json:"updated_at"`
	DeletedAt          *time.Time                  `json:"deleted_at,omitempty"`
}

func (Message) parleyPayload() {}

// Set holds what rendering one channel needs: its view and the profiles of the people involved.
type Set struct {
	keys     *apps.Keyring
	AppID    uuid.UUID
	View     *disclosure.ChannelView
	Profiles map[ids.UserID]disclosure.Profile
	Reacts   *messages.ReactionSet
	Uploads  map[uuid.UUID]*files.Upload
}

// LoadMessages loads what rendering the messages needs beyond the set's profiles: the reaction counts, the own
// reactions of the viewers and the uploads of their attachments.
func (s *Set) LoadMessages(ctx context.Context, list []*messages.Message, viewers ...ids.UserID) error {
	if err := messages.Decrypt(ctx, s.keys, s.AppID, list...); err != nil {
		return err
	}
	r, err := messages.LoadReactions(ctx, s.AppID, list, viewers)
	if err != nil {
		return err
	}
	s.Reacts = r
	return s.loadUploads(ctx, list)
}

// LoadNewMessages is LoadMessages for the message of a message.new event: it has no reactions in that event. A
// reaction added later reaches clients as its own reaction.new event, which carries the counts, so a client that
// applies the events in order has the right state, and the two reaction queries per render are saved.
func (s *Set) LoadNewMessages(ctx context.Context, list []*messages.Message) error {
	if err := messages.Decrypt(ctx, s.keys, s.AppID, list...); err != nil {
		return err
	}
	s.Reacts = nil
	return s.loadUploads(ctx, list)
}

func (s *Set) loadUploads(ctx context.Context, list []*messages.Message) error {
	var uploadIDs []uuid.UUID
	for _, m := range list {
		if m == nil {
			continue
		}
		for _, a := range m.StoredAttachments() {
			if id, err := uuid.Parse(a.UploadID); err == nil {
				uploadIDs = append(uploadIDs, id)
			}
		}
	}
	var err error
	if s.Uploads, err = files.GetMany(ctx, s.AppID, uploadIDs); err != nil {
		return err
	}
	return files.OpenNames(ctx, s.keys, s.AppID, s.Uploads)
}

// Attachment is one attachment as a viewer sees it.
type Attachment struct {
	Type     string `json:"type" enum:"file,url"`
	UploadID string `json:"upload_id,omitempty"`
	Name     string `json:"name,omitempty"`
	MIME     string `json:"mime,omitempty"`
	Size     int64  `json:"size,omitempty"`
	URL      string `json:"url" doc:"For a file: the download route. For a url: the external URL."`
}

func (s *Set) attachments(v Viewer, m *messages.Message) []Attachment {
	out := []Attachment{}
	// With the file name rule replace, every viewer but the uploader sees attachment-<n>.<ext> (§9.6).
	replace := s.View != nil && s.View.Policy != nil && s.View.Policy.Metadata.FileNames != "keep" && !v.Server &&
		(m.UserID == nil || *m.UserID != string(v.UserID))
	for i, a := range m.StoredAttachments() {
		if a.URL != "" {
			out = append(out, Attachment{Type: "url", URL: a.URL})
			continue
		}
		id, err := uuid.Parse(a.UploadID)
		if err != nil {
			continue
		}
		u := s.Uploads[id]
		if u == nil {
			continue // removed since (user delete, retention)
		}
		name := u.DisplayName
		if replace {
			name = files.ReplacedName(i+1, u.DisplayName, u.MIME)
		}
		out = append(out, Attachment{Type: "file", UploadID: a.UploadID, Name: name, MIME: u.MIME, Size: u.Size,
			URL: "/v1/uploads/" + a.UploadID})
	}
	return out
}

// Load builds a Set for a channel and the users named.
func Load(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, ch *channels.Channel, people []ids.UserID) (*Set, error) {
	slices.Sort(people)
	people = slices.Compact(people)
	profiles, err := channels.Profiles(ctx, appID, people)
	if err != nil {
		return nil, err
	}
	view, err := channels.View(ctx, keys, ch)
	if err != nil {
		return nil, err
	}
	return &Set{keys: keys, AppID: appID, View: view, Profiles: profiles}, nil
}

// LoadMany loads the sets of many channels with one profile query for the people of all of them. Each set has its
// own channel view; the profiles are shared, and a set resolves only the people that its caller asks for.
func LoadMany(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, chans []*channels.Channel, people []ids.UserID) (map[string]*Set, error) {
	slices.Sort(people)
	people = slices.Compact(people)
	profiles, err := channels.Profiles(ctx, appID, people)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*Set, len(chans))
	for _, ch := range chans {
		view, err := channels.View(ctx, keys, ch)
		if err != nil {
			return nil, err
		}
		out[string(ch.CID())] = &Set{keys: keys, AppID: appID, View: view, Profiles: profiles}
	}
	return out, nil
}

// LoadMessagesMany is LoadMessages for the messages of many sets at once: the reactions and uploads load in one pass
// and every set gets them.
func LoadMessagesMany(ctx context.Context, sets map[string]*Set, list []*messages.Message, viewers ...ids.UserID) error {
	var loader *Set
	for _, s := range sets {
		loader = &Set{keys: s.keys, AppID: s.AppID}
		break
	}
	if loader == nil || len(list) == 0 {
		return nil
	}
	if err := loader.LoadMessages(ctx, list, viewers...); err != nil {
		return err
	}
	for _, s := range sets {
		s.Reacts, s.Uploads = loader.Reacts, loader.Uploads
	}
	return nil
}

// People returns the user IDs that messages refer to.
func People(list ...*messages.Message) []ids.UserID {
	var out []ids.UserID
	for _, m := range list {
		if m == nil {
			continue
		}
		if m.UserID != nil {
			out = append(out, ids.UserID(*m.UserID))
		}
		for _, u := range m.Mentions {
			out = append(out, ids.UserID(u))
		}
		for _, u := range m.ThreadParticipants {
			out = append(out, ids.UserID(u))
		}
	}
	return out
}

// Ref resolves one user for the viewer.
func (s *Set) Ref(v Viewer, id ids.UserID) disclosure.ParticipantRef {
	p, ok := s.Profiles[id]
	if !ok {
		p = disclosure.Profile{UserID: id, Deleted: true}
	}
	if v.Handles {
		return disclosure.ResolveHandles(p, s.View)
	}
	if v.Server {
		return disclosure.ResolveApp(p)
	}
	return disclosure.Resolve(v.UserID, p, s.View)
}

func (s *Set) refs(v Viewer, list []string) []disclosure.ParticipantRef {
	out := make([]disclosure.ParticipantRef, 0, len(list))
	for _, id := range list {
		r := s.Ref(v, ids.UserID(id))
		if r.Level() == disclosure.Hidden {
			continue // hidden subjects are left out of lists (§9.5)
		}
		out = append(out, r)
	}
	return out
}

// Message renders one message for a viewer.
func (s *Set) Message(v Viewer, m *messages.Message) Message {
	out := Message{
		ID: m.ID().String(), CID: m.CID, Seq: m.Seq, Type: m.Type, Text: &m.Text, Erased: m.Erased,
		ShowInChannel: m.ShowInChannel, Silent: m.Silent, Revision: m.Revision, ReplyCount: m.ReplyCount,
		Attachments: s.attachments(v, m), Preview: m.StoredPreview(), Custom: m.Custom.Object().Raw,
		CreatedAt: m.CreatedAt(), UpdatedAt: m.UpdatedAt(), DeletedAt: m.DeletedAt,
		Mentions: s.refs(v, m.Mentions), ThreadParticipants: s.refs(v, m.ThreadParticipants),
		ReactionCounts: s.Reacts.Counts(m.ID()), OwnReactions: s.Reacts.Own(m.ID(), v.UserID),
	}
	if m.UserID != nil {
		r := s.Ref(v, ids.UserID(*m.UserID))
		out.User = &r
		if m.ClientMsgID != nil && (v.Server || *m.UserID == string(v.UserID)) {
			out.ClientMsgID = *m.ClientMsgID
		}
		if r.Level() != disclosure.Full {
			out.CreatedAt, out.UpdatedAt = s.Time(out.CreatedAt), s.Time(out.UpdatedAt)
			if out.DeletedAt != nil {
				d := s.Time(*out.DeletedAt)
				out.DeletedAt = &d
			}
		}
	}
	if m.Audience != nil {
		out.Audience = m.Audience
	}
	if m.ParentID != nil {
		out.ParentID = m.ParentID.String()
	}
	if m.QuotedID != nil {
		out.QuotedMessageID = m.QuotedID.String()
	}
	if m.Erased {
		out.Text = nil
		out.Attachments = []Attachment{}
		out.Preview = nil
		out.Custom = json.RawMessage("{}")
	}
	if m.Type == messages.TypeDeleted {
		empty := ""
		out.Text = &empty
		out.Erased = false
		out.Attachments = []Attachment{}
		out.Preview = nil
		out.Custom = json.RawMessage("{}")
		out.Mentions = []disclosure.ParticipantRef{}
		out.ReactionCounts = map[string]int{}
		out.OwnReactions = []string{}
	}
	return out
}

// Channel is a channel as a viewer sees it.
type Channel struct {
	CID         string                     `json:"cid"`
	Type        string                     `json:"type"`
	ID          string                     `json:"id"`
	Name        string                     `json:"name"`
	Image       string                     `json:"image,omitempty"`
	Custom      json.RawMessage            `json:"custom" parley:"opaque"`
	CreatedBy   *disclosure.ParticipantRef `json:"created_by,omitempty"`
	MemberCount int                        `json:"member_count"`
	Frozen      bool                       `json:"frozen"`
	SlowModeS   int                        `json:"slow_mode_s" doc:"Slow mode: seconds between two messages of one user who is not a moderator; 0 is off"`
	LastSeq     int64                      `json:"last_seq"`
	Record      bool                       `json:"record" doc:"A record channel keeps every event in a hash chain (§10)"`
	LegalHold   *bool                      `json:"legal_hold,omitempty" doc:"Only for a server token or the dashboard: a legal hold applies"`
	Policy      *ChannelPolicy             `json:"policy,omitempty" doc:"Policy channels: the stage and the viewer's place in the policy"`
	CreatedAt   time.Time                  `json:"created_at"`
	UpdatedAt   time.Time                  `json:"updated_at"`
}

func (Channel) parleyPayload() {}

// ChannelPolicy is what a member needs to know about the policy of a channel: the stage, the member's own party
// and alias, and how each party sees the member. It holds no other person (§9).
type ChannelPolicy struct {
	Stage      string        `json:"stage"`
	Stages     []string      `json:"stages"`
	Party      string        `json:"party,omitempty" doc:"The viewer's party"`
	PartyLabel string        `json:"party_label,omitempty"`
	Alias      string        `json:"alias,omitempty" doc:"The viewer's alias in this channel"`
	Signed     bool          `json:"signed"`
	CanSign    bool          `json:"can_sign"`
	Audiences  [][]string    `json:"audiences" doc:"The audiences the viewer may choose for a restricted message"`
	NameGuard  string        `json:"name_guard"`
	SeenAs     []PartyView   `json:"seen_as" doc:"For each party: the level at which its members see the viewer"`
	Parties    []PartyLabel  `json:"parties"`
	Metadata   PolicyDetails `json:"metadata"`
}

// PartyView is the level at which the members of one party see the viewer.
type PartyView struct {
	Party string           `json:"party"`
	Label string           `json:"label"`
	Level disclosure.Level `json:"level"`
}

// PartyLabel is a party with its display label.
type PartyLabel struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// PolicyDetails are the metadata controls that clients apply in their views (§9.6).
type PolicyDetails = disclosure.Metadata

func (s *Set) policy(v Viewer, ch *channels.Channel) *ChannelPolicy {
	d := s.View.Policy
	if d == nil || ch.PolicyVersionID == nil {
		return nil
	}
	p := &ChannelPolicy{Stage: s.View.Stage, Stages: d.Stages, NameGuard: d.NameGuard, Metadata: d.Metadata,
		Audiences: [][]string{}, SeenAs: []PartyView{}, Parties: []PartyLabel{}}
	for _, party := range d.Parties {
		p.Parties = append(p.Parties, PartyLabel{Name: party.Name, Label: party.Label})
	}
	if v.backend() {
		return p
	}
	m, ok := s.View.Members[v.UserID]
	if !ok {
		return p
	}
	p.Party, p.PartyLabel, p.Signed, p.CanSign = m.Party, d.PartyLabel(m.Party), m.Signed, d.CanSign(m.Party) && !m.Signed
	p.Alias = strings.ReplaceAll(d.Aliases[m.Party], "{n}", strconv.Itoa(m.AliasNo))
	if aud := d.Audiences[m.Party]; aud != nil {
		p.Audiences = aud
	}
	for _, party := range d.Parties {
		l, ok := d.Cell(s.View.Stage, party.Name, m.Party)
		if !ok {
			l = disclosure.Hidden
		}
		if m.Signed {
			l = disclosure.Full
		}
		p.SeenAs = append(p.SeenAs, PartyView{Party: party.Name, Label: party.Label, Level: l})
	}
	return p
}

// Channel renders a channel. The channel's own last_message_at is never returned to clients (§7.4).
func (s *Set) Channel(v Viewer, ch *channels.Channel) Channel {
	out := Channel{CID: ch.ID().CID, Type: ch.Type, ID: ch.ChannelID, Name: ch.Name, Image: ch.Image,
		Custom: ch.Custom.Object().Raw, MemberCount: ch.MemberCount, Frozen: ch.Frozen, SlowModeS: ch.SlowModeS, LastSeq: ch.LastSeq, Record: ch.Record,
		CreatedAt: ch.CreatedAt(), UpdatedAt: ch.UpdatedAt(), Policy: s.policy(v, ch)}
	if v.backend() {
		held := ch.LegalHold
		out.LegalHold = &held
	}
	if ch.CreatedBy != "" {
		r := s.Ref(v, ids.UserID(ch.CreatedBy))
		if r.Level() != disclosure.Hidden {
			out.CreatedBy = &r
		}
	}
	return out
}

// Member is a membership as a viewer sees it.
type Member struct {
	User        disclosure.ParticipantRef `json:"user"`
	ChannelRole string                    `json:"channel_role"`
	JoinedAt    time.Time                 `json:"joined_at"`
}

func (Member) parleyPayload() {}

// Members renders the members a viewer may see. Hidden members are left out; with the member list rule
// own_party_only, a member sees only the members of the own party (§9.6).
func (s *Set) Members(v Viewer, list []*channels.Member) []Member {
	out := make([]Member, 0, len(list))
	ownParty := ""
	if d := s.View.Policy; d != nil && !v.backend() && d.Metadata.MemberList == "own_party_only" {
		ownParty = s.View.Party(v.UserID)
		if ownParty == "" {
			return out
		}
	}
	for _, m := range list {
		if ownParty != "" && m.Party != ownParty && ids.UserID(m.ID().UserID) != v.UserID {
			continue
		}
		r := s.Ref(v, ids.UserID(m.ID().UserID))
		if r.Level() == disclosure.Hidden {
			continue
		}
		out = append(out, Member{User: r, ChannelRole: m.ChannelRole, JoinedAt: m.JoinedAt})
	}
	return out
}

// Membership is the viewer's own membership with read state (a self reference, always full).
type Membership struct {
	ChannelRole    string     `json:"channel_role"`
	LastReadSeq    int64      `json:"last_read_seq"`
	LastReadAt     *time.Time `json:"last_read_at,omitempty"`
	UnreadCount    int        `json:"unread_count"`
	UnreadMentions int        `json:"unread_mentions"`
	NotifyLevel    string     `json:"notify_level"`
	Muted          bool       `json:"muted"`
	Hidden         bool       `json:"hidden"`
}

// OwnMembership renders the viewer's membership.
func OwnMembership(m *channels.Member) *Membership {
	if m == nil {
		return nil
	}
	muted := m.MutedUntil != nil && m.MutedUntil.After(time.Now())
	return &Membership{ChannelRole: m.ChannelRole, LastReadSeq: m.LastReadSeq, LastReadAt: m.LastReadAt,
		UnreadCount: m.UnreadCount, UnreadMentions: m.UnreadMentions, NotifyLevel: m.NotifyLevel, Muted: muted, Hidden: m.Hidden}
}

// AppRef renders a subject at the app level (no channel policy applies).
func AppRef(p disclosure.Profile) disclosure.ParticipantRef { return disclosure.ResolveApp(p) }

// Visible reports whether a viewer may see a message: the audience and block filters of §8.3. A restricted
// message reaches only its audience (§9.7). A block applies in a channel without a policy, and in a policy channel
// only to a sender that the viewer sees at full there (§7.5). The set must hold the sender's profile.
func (s *Set) Visible(v Viewer, blocks users.Blocks, m *messages.Message) bool {
	if v.backend() || m.UserID != nil && *m.UserID == string(v.UserID) {
		return true
	}
	if !messages.InAudience(s.View, v.UserID, m) {
		return false
	}
	if m.UserID == nil {
		return true
	}
	sender := ids.UserID(*m.UserID)
	if !blocks.Has(v.UserID, sender) {
		return true
	}
	return s.Ref(v, sender).Level() != disclosure.Full
}

// Filter returns the visibility filter of one viewer in a channel, for history, threads and the channel list.
func Filter(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, ch *channels.Channel, v Viewer) (func(*messages.Message) bool, error) {
	if v.backend() {
		return nil, nil
	}
	blocks, err := users.LoadBlocks(ctx, appID, []ids.UserID{v.UserID}, nil)
	if err != nil {
		return nil, err
	}
	return FilterWith(ctx, keys, appID, ch, v, blocks)
}

// FilterWith is Filter with the viewer's blocks already loaded, for a caller that renders many channels.
func FilterWith(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, ch *channels.Channel, v Viewer, blocks users.Blocks) (func(*messages.Message) bool, error) {
	if v.backend() {
		return nil, nil
	}
	blocked := blocks.Of(v.UserID)
	if len(blocked) == 0 && ch.PolicyVersionID == nil {
		return nil, nil
	}
	set, err := Load(ctx, keys, appID, ch, blocked)
	if err != nil {
		return nil, err
	}
	return func(m *messages.Message) bool { return set.Visible(v, blocks, m) }, nil
}

// Time truncates a time to the timestamp precision of the channel's policy (§9.6). The caller applies it for a
// viewer below full of the subject that the time belongs to.
func (s *Set) Time(t time.Time) time.Time {
	if s.View == nil || s.View.Policy == nil {
		return t
	}
	switch s.View.Policy.Metadata.Timestamps {
	case "minute":
		return t.Truncate(time.Minute)
	case "hour":
		return t.Truncate(time.Hour)
	case "exact":
		return t
	}
	return t.Truncate(time.Hour) // an unknown precision shows the least (SI-03)
}

// ReactionAuthor renders the author of a reaction for a viewer: nil when the policy shows counts only (except
// for the viewer's own reactions) or when the author is hidden (§9.6).
func (s *Set) ReactionAuthor(v Viewer, who ids.UserID) *disclosure.ParticipantRef {
	if !v.Server && (v.Handles || who != v.UserID) && s.View.Policy != nil && s.View.Policy.Metadata.ReactionAuthors != "rendered" {
		return nil
	}
	r := s.Ref(v, who)
	if r.Level() == disclosure.Hidden {
		return nil
	}
	return &r
}
