// Package disclosure decides what a viewer sees of each person (§9). Resolve is the only way to build the
// user part of an outgoing payload: ParticipantRef has only unexported fields.
package disclosure

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/ids"
)

// Level is what a viewer sees of a subject.
type Level string

// Disclosure levels, from least to most disclosing.
const (
	Hidden Level = "hidden"
	Alias  Level = "alias"
	Full   Level = "full"
)

// Profile is the plain input that channels and users build for the resolver.
type Profile struct {
	UserID   ids.UserID
	Name     string
	Image    string
	Role     string
	Email    string
	Custom   json.RawMessage
	Deleted  bool
	LastSeen *time.Time
	Online   bool
	Presence bool // Online is known
}

// Member is what the resolver needs to know about one member (or past member) of a policy channel.
type Member struct {
	Party   string
	AliasNo int
	Signed  bool
	Active  bool // false for a member who left
}

// ChannelView is what the resolver needs to know about a channel. A nil Policy is a channel without a policy:
// every member sees every other member at full.
type ChannelView struct {
	AppID     string
	CID       ids.CID
	Policy    *Definition
	Stage     string
	Members   map[ids.UserID]Member
	HandleKey []byte
}

// ParticipantRef is the rendered user part of a payload. Only the resolver builds one.
type ParticipantRef struct {
	id     string
	name   string
	image  string
	role   string
	party  string
	level  Level
	custom json.RawMessage
	online *bool
}

// faultPair makes the resolver fail for one (cid, viewer, subject) triple: the fault pass of the leak suite
// (§24.5 step 5). It is empty in normal operation.
var faultPair atomic.Pointer[[3]string]

// SetFault makes the resolver fail for one pair in one channel, or clears the fault with empty strings.
func SetFault(cid ids.CID, viewer, subject ids.UserID) {
	if cid == "" {
		faultPair.Store(nil)
		return
	}
	faultPair.Store(&[3]string{string(cid), string(viewer), string(subject)})
}

// Level returns the level at which viewer sees subject in the channel (§9.5). Self is always full. When the
// resolver cannot decide, the level is hidden and the error is logged (SI-03).
func (v *ChannelView) Level(viewer, subject ids.UserID) Level {
	if v == nil || v.Policy == nil || viewer == subject {
		return Full
	}
	if f := faultPair.Load(); f != nil && f[0] == string(v.CID) && f[1] == string(viewer) && f[2] == string(subject) {
		logResolverError(v, viewer, subject, "injected fault")
		return Hidden
	}
	sm, ok := v.Members[subject]
	if !ok {
		logResolverError(v, viewer, subject, "the subject has no party in this channel")
		return Hidden
	}
	if sm.Signed {
		return Full
	}
	vm, ok := v.Members[viewer]
	if !ok || !vm.Active {
		logResolverError(v, viewer, subject, "the viewer is not a member with a party")
		return Hidden
	}
	l, ok := v.Policy.Cell(v.Stage, vm.Party, sm.Party)
	if !ok {
		logResolverError(v, viewer, subject, "no matrix cell for this pair and stage")
		return Hidden
	}
	return l
}

// FullForAll reports whether every viewer in the channel sees subject at full.
func (v *ChannelView) FullForAll(subject ids.UserID) bool {
	if v == nil || v.Policy == nil {
		return true
	}
	for viewer, m := range v.Members {
		if m.Active && v.Level(viewer, subject) != Full {
			return false
		}
	}
	return true
}

// Party returns the party of a member, or "".
func (v *ChannelView) Party(u ids.UserID) string {
	if v == nil {
		return ""
	}
	return v.Members[u].Party
}

// Handle returns the handle of a subject in this channel (§9.4): "h_" and 20 base32 characters of an HMAC of
// (app, cid, user).
func (v *ChannelView) Handle(u ids.UserID) string {
	return Handle(v.HandleKey, v.AppID, v.CID, u)
}

var handleEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// Handle computes the handle of a user in a channel with the app's handle key.
func Handle(key []byte, appID string, cid ids.CID, u ids.UserID) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(appID))
	mac.Write([]byte{0})
	mac.Write([]byte(cid))
	mac.Write([]byte{0})
	mac.Write([]byte(u))
	return "h_" + strings.ToLower(handleEncoding.EncodeToString(mac.Sum(nil)))[:20]
}

// observer receives the time of each resolve of one view: parley_resolver_seconds. One server runs in a process, so
// one observer is enough.
var observer atomic.Pointer[func(time.Duration)]

// Observe sets the function that receives the time of each Resolve and ResolveHandles call, or clears it with nil.
func Observe(f func(time.Duration)) {
	if f == nil {
		observer.Store(nil)
		return
	}
	observer.Store(&f)
}

// Resolve renders subject for viewer in a channel (§9.5).
func Resolve(viewer ids.UserID, subject Profile, view *ChannelView) ParticipantRef {
	if o := observer.Load(); o != nil {
		start := time.Now()
		r := resolve(viewer, subject, view)
		(*o)(time.Since(start))
		return r
	}
	return resolve(viewer, subject, view)
}

func resolve(viewer ids.UserID, subject Profile, view *ChannelView) ParticipantRef {
	if view == nil || view.Policy == nil {
		return full(subject, "")
	}
	switch view.Level(viewer, subject.UserID) {
	case Full:
		r := full(subject, view.Party(subject.UserID))
		if viewer != subject.UserID && view.Policy.Metadata.Presence != "rendered" {
			r.online = nil // presence none: members learn nothing about each other's presence (§9.6)
		}
		return r
	case Alias:
		return view.alias(subject.UserID)
	}
	return HiddenRef(view.Policy.HiddenLabel)
}

// ResolveFull renders a subject at full for a viewer who sees through the policy: a server call, an audited
// dashboard view (§6.3). In a policy channel the reference carries the party.
func ResolveFull(subject Profile, view *ChannelView) ParticipantRef {
	if view == nil || view.Policy == nil {
		return full(subject, "")
	}
	return full(subject, view.Party(subject.UserID))
}

// HandlesLabel is the name of a subject for a handles viewer in a channel without a policy.
const HandlesLabel = "Member"

// ResolveHandles renders a subject for a viewer with no full cells: a webhook with disclosure handles, or a policy
// with server_view handles (REQ-INT-007). A subject is at most alias. It is hidden when no party of the channel
// sees it above hidden at the current stage. In a channel without a policy every subject is an alias with the
// label "Member". A subject without a party is hidden (SI-03).
func ResolveHandles(subject Profile, view *ChannelView) ParticipantRef {
	if o := observer.Load(); o != nil {
		start := time.Now()
		r := resolveHandles(subject, view)
		(*o)(time.Since(start))
		return r
	}
	return resolveHandles(subject, view)
}

func resolveHandles(subject Profile, view *ChannelView) ParticipantRef {
	if view == nil {
		return HiddenRef("")
	}
	if view.Policy == nil {
		h := view.Handle(subject.UserID)
		return ParticipantRef{id: h, name: HandlesLabel, image: aliasAvatar(h, HandlesLabel), level: Alias}
	}
	sm, ok := view.Members[subject.UserID]
	if !ok {
		logResolverError(view, "", subject.UserID, "the subject has no party in this channel (handles view)")
		return HiddenRef(view.Policy.HiddenLabel)
	}
	if !sm.Signed {
		seen := false
		for _, p := range view.Policy.Parties {
			if l, ok := view.Policy.Cell(view.Stage, p.Name, sm.Party); ok && l != Hidden {
				seen = true
				break
			}
		}
		if !seen {
			return HiddenRef(view.Policy.HiddenLabel)
		}
	}
	return view.alias(subject.UserID)
}

// ResolveApp renders a subject at the app level: a user's own profile, or a context without a policy channel.
func ResolveApp(subject Profile) ParticipantRef { return full(subject, "") }

func full(p Profile, party string) ParticipantRef {
	if p.Deleted {
		return ParticipantRef{id: string(p.UserID), name: "Deleted user", level: Full, party: party}
	}
	custom := p.Custom
	if len(custom) == 0 {
		custom = json.RawMessage("{}")
	}
	r := ParticipantRef{id: string(p.UserID), name: p.Name, image: p.Image, role: p.Role, level: Full, custom: custom, party: party}
	if p.Presence {
		online := p.Online
		r.online = &online
	}
	return r
}

func (v *ChannelView) alias(u ids.UserID) ParticipantRef {
	m := v.Members[u]
	name := strings.ReplaceAll(v.Policy.Aliases[m.Party], "{n}", strconv.Itoa(m.AliasNo))
	h := v.Handle(u)
	return ParticipantRef{id: h, name: name, image: aliasAvatar(h, name), party: m.Party, level: Alias}
}

// HiddenRef is the rendering of a subject at level hidden (§9.5).
func HiddenRef(label string) ParticipantRef {
	if label == "" {
		label = "Participant"
	}
	return ParticipantRef{id: "hidden", name: label, image: genericAvatar, level: Hidden}
}

// genericAvatar is the image of a hidden subject: a dashed circle.
var genericAvatar = svgDataURI(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><circle cx="16" cy="16" r="14" fill="none" stroke="#8a94a6" stroke-width="2" stroke-dasharray="4 3"/></svg>`)

// aliasAvatar is a generated image for an alias: a rounded square with a colour from the handle and the initials
// of the alias.
func aliasAvatar(handle, name string) string {
	sum := sha256.Sum256([]byte(handle))
	hue := int(sum[0])<<8 | int(sum[1])
	initials := ""
	for _, w := range strings.Fields(name) {
		r := []rune(w)
		initials += string(r[0])
		if len([]rune(initials)) == 2 {
			break
		}
	}
	return svgDataURI(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="8" fill="hsl(%d 45%% 45%%)"/><text x="16" y="21" font-family="sans-serif" font-size="13" text-anchor="middle" fill="#fff">%s</text></svg>`,
		hue%360, xmlEscape(initials)))
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

func svgDataURI(svg string) string {
	return "data:image/svg+xml," + strings.ReplaceAll(url.PathEscape(svg), "+", "%2B")
}

// ID returns the rendered ID: a user ID at full, a handle below it, or "hidden".
func (r ParticipantRef) ID() string { return r.id }

// Level returns the rendered level.
func (r ParticipantRef) Level() Level { return r.level }

// Name returns the rendered name: the profile name at full, the alias below it, or the hidden label.
func (r ParticipantRef) Name() string { return r.name }

// IsZero reports whether r was never resolved.
func (r ParticipantRef) IsZero() bool { return r.level == "" }

// Participant is the JSON form of a ParticipantRef.
type Participant struct {
	ID     string          `json:"id" doc:"The user ID at full, a handle below it, or hidden"`
	Name   string          `json:"name"`
	Image  string          `json:"image,omitempty"`
	Role   string          `json:"role,omitempty"`
	Party  string          `json:"party,omitempty"`
	Level  Level           `json:"level" enum:"full,alias,hidden"`
	Custom json.RawMessage `json:"custom,omitempty"`
	Online *bool           `json:"online,omitempty"`
}

// MarshalJSON writes the rendered fields.
func (r ParticipantRef) MarshalJSON() ([]byte, error) {
	return json.Marshal(Participant{ID: r.id, Name: r.name, Image: r.image, Role: r.role, Party: r.party, Level: r.level, Custom: r.custom, Online: r.online})
}

// Schema describes ParticipantRef in the OpenAPI document.
func (ParticipantRef) Schema(reg huma.Registry) *huma.Schema {
	return reg.Schema(reflect.TypeFor[Participant](), true, "ParticipantRef")
}

// logResolverError records a resolver failure; the caller renders hidden (SI-03).
func logResolverError(view *ChannelView, viewer, subject ids.UserID, reason string) {
	slog.Error("resolver failed closed", "cid", view.CID, "viewer_hash", hashID(string(viewer)), "subject_hash", hashID(string(subject)), "reason", reason)
}
