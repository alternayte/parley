package render

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/moderation"
	"github.com/alternayte/parley/internal/modrules"
)

// Flag is a flag of a message or a report of a user, as the customer's backend sees it: in the review queue, and in
// flag.new and report.new (§14). People are rendered through the resolver for the backend viewer.
type Flag struct {
	ID        string                     `json:"id"`
	Kind      string                     `json:"kind" enum:"flag,report" doc:"flag: a flag of a message; report: a report of a user"`
	CID       string                     `json:"cid,omitempty" doc:"The channel of the flagged message or of the report"`
	Message   *Message                   `json:"message,omitempty" doc:"flag: the flagged message"`
	User      *disclosure.ParticipantRef `json:"user,omitempty" doc:"report: the reported user"`
	Reporter  *disclosure.ParticipantRef `json:"reporter,omitempty" doc:"Left out for a flag of the backend or of a blocklist"`
	Reason    string                     `json:"reason"`
	Status    string                     `json:"status" enum:"open,dismissed,actioned"`
	Decision  string                     `json:"decision,omitempty" enum:"dismiss,delete_message,ban_user,freeze_channel"`
	DecidedAt *time.Time                 `json:"decided_at,omitempty"`
	CreatedAt time.Time                  `json:"created_at"`
}

func (Flag) parleyPayload() {}

// Flags renders flags for a backend viewer (a server viewer, or a handles webhook). A report without a channel names
// a user at the app level: a handles viewer gets nothing for it.
func Flags(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, v Viewer, list []*moderation.Flag) ([]Flag, error) {
	out := make([]Flag, 0, len(list))
	for _, f := range list {
		item := Flag{ID: f.ID.String(), Kind: "flag", CID: f.CID, Reason: f.Reason, Status: f.Status, Decision: f.Decision,
			DecidedAt: f.DecidedAt, CreatedAt: f.CreatedAt}
		if f.TargetKind == moderation.TargetUser {
			item.Kind = "report"
		}
		if f.CID == "" {
			if v.Handles {
				continue
			}
			profiles, err := channels.Profiles(ctx, appID, []ids.UserID{ids.UserID(f.TargetUser), f.ReporterID})
			if err != nil {
				return nil, err
			}
			u := AppRef(profileOf(profiles, ids.UserID(f.TargetUser)))
			item.User = &u
			if f.ReporterID != "" {
				r := AppRef(profileOf(profiles, f.ReporterID))
				item.Reporter = &r
			}
			out = append(out, item)
			continue
		}
		ch, err := channels.Get(ctx, appID, ids.CID(f.CID))
		if errors.Is(err, channels.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var m *messages.Message
		if f.MessageID != nil {
			if m, err = messages.Get(ctx, appID, *f.MessageID); err != nil && !errors.Is(err, messages.ErrNotFound) {
				return nil, err
			}
		}
		var people []ids.UserID
		if f.ReporterID != "" {
			people = append(people, f.ReporterID)
		}
		if item.Kind == "report" {
			people = append(people, ids.UserID(f.TargetUser))
		}
		if m != nil {
			people = append(people, People(m)...)
		}
		set, err := Load(ctx, keys, appID, ch, people)
		if err != nil {
			return nil, err
		}
		if m != nil {
			if err := set.LoadMessages(ctx, []*messages.Message{m}); err != nil {
				return nil, err
			}
			msg := set.Message(v, m)
			item.Message = &msg
		}
		if item.Kind == "report" {
			u := set.Ref(v, ids.UserID(f.TargetUser))
			item.User = &u
		}
		if f.ReporterID != "" {
			r := set.Ref(v, f.ReporterID)
			item.Reporter = &r
		}
		out = append(out, item)
	}
	return out, nil
}

func profileOf(p map[ids.UserID]disclosure.Profile, u ids.UserID) disclosure.Profile {
	if got, ok := p[u]; ok {
		return got
	}
	return disclosure.Profile{UserID: u, Deleted: true}
}

// Ban is a ban as the backend sees it.
type Ban struct {
	User      disclosure.ParticipantRef `json:"user"`
	CID       string                    `json:"cid,omitempty" doc:"The channel of a channel ban; left out for an app-wide ban"`
	Reason    string                    `json:"reason"`
	ExpiresAt *time.Time                `json:"expires_at,omitempty" doc:"Left out for a ban without an end"`
	CreatedAt time.Time                 `json:"created_at"`
}

func (Ban) parleyPayload() {}

// Bans renders bans for a server viewer: every user at full.
func Bans(ctx context.Context, appID uuid.UUID, list []*modrules.Ban) ([]Ban, error) {
	people := make([]ids.UserID, 0, len(list))
	for _, b := range list {
		people = append(people, b.UserID)
	}
	profiles, err := channels.Profiles(ctx, appID, people)
	if err != nil {
		return nil, err
	}
	out := make([]Ban, 0, len(list))
	for _, b := range list {
		out = append(out, Ban{User: AppRef(profileOf(profiles, b.UserID)), CID: b.CID, Reason: b.Reason, ExpiresAt: b.ExpiresAt,
			CreatedAt: b.CreatedAt})
	}
	return out, nil
}
