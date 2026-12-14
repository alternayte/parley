// Package disclosure decides what a viewer sees of each person (§9). Resolve is the only way to build the
// user part of an outgoing payload: ParticipantRef has only unexported fields.
package disclosure

import (
	"encoding/json"
	"log/slog"
	"reflect"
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
	Custom   json.RawMessage
	Deleted  bool
	LastSeen *time.Time
	Online   bool
	Presence bool // Online is known
}

// ChannelView is what the resolver needs to know about a channel. A nil Policy is a channel without a policy:
// every member sees every other member at full.
type ChannelView struct {
	CID    ids.CID
	Policy *Policy
	Stage  string
}

// ParticipantRef is the rendered user part of a payload. Only Resolve and ResolveApp build one.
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

// Resolve renders subject for viewer in a channel (§9.5).
func Resolve(viewer ids.UserID, subject Profile, view *ChannelView) ParticipantRef {
	if view == nil || view.Policy == nil || viewer == subject.UserID {
		return full(subject)
	}
	return view.Policy.resolve(viewer, subject, view)
}

// ResolveApp renders a subject at the app level: a user's own profile, or a context without a policy channel.
func ResolveApp(subject Profile) ParticipantRef { return full(subject) }

func full(p Profile) ParticipantRef {
	if p.Deleted {
		return ParticipantRef{id: string(p.UserID), name: "Deleted user", level: Full}
	}
	custom := p.Custom
	if len(custom) == 0 {
		custom = json.RawMessage("{}")
	}
	r := ParticipantRef{id: string(p.UserID), name: p.Name, image: p.Image, role: p.Role, level: Full, custom: custom}
	if p.Presence {
		online := p.Online
		r.online = &online
	}
	return r
}

// HiddenRef is the rendering of a subject at level hidden (§9.5).
func HiddenRef(label string) ParticipantRef {
	if label == "" {
		label = "Participant"
	}
	return ParticipantRef{id: "hidden", name: label, image: "", level: Hidden}
}

// ID returns the rendered ID: a user ID at full, a handle below it, or "hidden".
func (r ParticipantRef) ID() string { return r.id }

// Level returns the rendered level.
func (r ParticipantRef) Level() Level { return r.level }

// IsZero reports whether r was never resolved.
func (r ParticipantRef) IsZero() bool { return r.level == "" }

type Participant struct {
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	Image  string          `json:"image,omitempty"`
	Role   string          `json:"role,omitempty"`
	Party  string          `json:"party,omitempty"`
	Level  Level           `json:"level"`
	Custom json.RawMessage `json:"custom,omitempty"`
	Online *bool           `json:"online,omitempty"`
}

// MarshalJSON writes the rendered fields.
func (r ParticipantRef) MarshalJSON() ([]byte, error) {
	return json.Marshal(Participant{ID: r.id, Name: r.name, Image: r.image, Role: r.role, Party: r.party, Level: r.level, Custom: r.custom, Online: r.online})
}

// Schema describes ParticipantRef in the OpenAPI document.
func (ParticipantRef) Schema(reg huma.Registry) *huma.Schema {
	s := reg.Schema(reflect.TypeFor[Participant](), true, "ParticipantRef")
	return s
}

// logResolverError records a resolver failure; the caller renders hidden (SI-03).
func logResolverError(view *ChannelView, viewer, subject ids.UserID, reason string) {
	slog.Error("resolver failed closed", "cid", view.CID, "viewer_hash", hashID(viewer), "subject_hash", hashID(subject), "reason", reason)
}
