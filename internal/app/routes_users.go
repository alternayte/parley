package app

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/users"
)

// UserInput is one user of an upsert or a partial update.
type UserInput struct {
	ID        string          `json:"id" minLength:"1" maxLength:"255"`
	Name      *string         `json:"name,omitempty" maxLength:"255"`
	Image     *string         `json:"image,omitempty" maxLength:"2048"`
	Role      *string         `json:"role,omitempty" enum:"user,moderator,admin"`
	Custom    json.RawMessage `json:"custom,omitempty" doc:"A JSON object of at most 5 KB"`
	Email     *string         `json:"email,omitempty"`
	Locale    *string         `json:"locale,omitempty" maxLength:"35"`
	Invisible *bool           `json:"invisible,omitempty"`
}

// UserPatch changes only the fields that it holds.
type UserPatch struct {
	Name      *string         `json:"name,omitempty" maxLength:"255"`
	Image     *string         `json:"image,omitempty" maxLength:"2048"`
	Role      *string         `json:"role,omitempty" enum:"user,moderator,admin"`
	Custom    json.RawMessage `json:"custom,omitempty" doc:"A JSON object of at most 5 KB"`
	Email     *string         `json:"email,omitempty"`
	Locale    *string         `json:"locale,omitempty" maxLength:"35"`
	Invisible *bool           `json:"invisible,omitempty"`
}

func (u UserInput) toInput() users.Input {
	return users.Input{ID: u.ID, Name: u.Name, Image: u.Image, Role: u.Role, Custom: u.Custom, Email: u.Email, Locale: u.Locale, Invisible: u.Invisible}
}

// UserView is a user as the server sees it (D-20: full).
type UserView struct {
	disclosure.ParticipantRef
	Email         string     `json:"email,omitempty"`
	Locale        string     `json:"locale,omitempty"`
	Invisible     bool       `json:"invisible"`
	DeactivatedAt *time.Time `json:"deactivated_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

func (UserView) parleyPayload() {}

// userViewDoc is the shape of UserView in the OpenAPI document: the rendered reference and the server-only fields.
type userViewDoc struct {
	disclosure.Participant
	Email         string     `json:"email,omitempty"`
	Locale        string     `json:"locale,omitempty"`
	Invisible     bool       `json:"invisible"`
	DeactivatedAt *time.Time `json:"deactivated_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// Schema describes UserView in the OpenAPI document.
func (UserView) Schema(reg huma.Registry) *huma.Schema {
	return reg.Schema(reflect.TypeFor[userViewDoc](), true, "UserView")
}

// MarshalJSON merges the rendered reference with the server-only fields.
func (v UserView) MarshalJSON() ([]byte, error) {
	ref, err := json.Marshal(v.ParticipantRef)
	if err != nil {
		return nil, err
	}
	type extra struct {
		Email         string     `json:"email,omitempty"`
		Locale        string     `json:"locale,omitempty"`
		Invisible     bool       `json:"invisible"`
		DeactivatedAt *time.Time `json:"deactivated_at,omitempty"`
		CreatedAt     time.Time  `json:"created_at"`
		UpdatedAt     time.Time  `json:"updated_at"`
	}
	more, err := json.Marshal(extra{v.Email, v.Locale, v.Invisible, v.DeactivatedAt, v.CreatedAt, v.UpdatedAt})
	if err != nil {
		return nil, err
	}
	return append(append(ref[:len(ref)-1], ','), more[1:]...), nil
}

func userView(u *users.User) UserView {
	p := channels.Profile(u)
	return UserView{ParticipantRef: disclosure.ResolveApp(p), Email: disclosure.AppEmail(p), Locale: u.Locale,
		Invisible: u.Invisible, DeactivatedAt: u.DeactivatedAt, CreatedAt: u.CreatedAt(), UpdatedAt: u.UpdatedAt()}
}

type upsertUsersIn struct {
	Body struct {
		Users []UserInput `json:"users" minItems:"1" maxItems:"100"`
	}
}

type usersOut struct {
	Body struct {
		Users []UserView `json:"users"`
	}
}

type listUsersIn struct {
	Query string `query:"q" maxLength:"255" doc:"Matches the start of the user ID or a part of the name, without case"`
	After string `query:"after" maxLength:"255" doc:"Cursor: the next value of the previous page"`
	Limit int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
}

type userListOut struct {
	Body struct {
		Users []UserView `json:"users"`
		Next  string     `json:"next,omitempty" doc:"The after value of the next page; left out on the last page"`
	}
}

type UserPath struct {
	UserID string `path:"user_id" minLength:"1" maxLength:"255"`
}

type userOut struct{ Body UserView }

// ContactList is the contact list of a user: the users whom that user may start a channel with when the app setting
// client_channel_creation is contacts.
type ContactList struct {
	Contacts []disclosure.ParticipantRef `json:"contacts"`
}

func (ContactList) parleyPayload() {}

type contactsOut struct{ Body ContactList }

type setContactsIn struct {
	UserPath
	Body struct {
		UserIDs []string `json:"user_ids" maxItems:"5000" doc:"The complete list. It replaces the stored list. Each ID must be a user of the app."`
	}
}

type updateUserIn struct {
	UserPath
	Body UserPatch
}

type meOut struct {
	Body struct {
		User                disclosure.ParticipantRef `json:"user"`
		TotalUnread         int                       `json:"total_unread_count"`
		UnseenNotifications int                       `json:"unseen_notifications" doc:"Notifications that are not seen and not read"`
		UnreadNotifications int                       `json:"unread_notifications" doc:"Notifications that are not read"`
	}
}

func (s *Server) userRoutes(api huma.API) {
	tags := []string{"Users"}
	handle(s, api, needModerator, huma.Operation{OperationID: "listUsers", Method: http.MethodGet, Path: "/v1/users", Tags: tags,
		Summary: "List the users of the app by ID", Description: "Users are shown at full. Deleted users are left out."},
		func(ctx context.Context, c *Caller, in *listUsersIn) (*userListOut, error) {
			out := &userListOut{}
			out.Body.Users = []UserView{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := users.List(ctx, c.App.ID(), in.Query, in.After, in.Limit)
				for _, u := range list {
					out.Body.Users = append(out.Body.Users, userView(u))
				}
				if len(list) == in.Limit {
					out.Body.Next = list[len(list)-1].ID().ID
				}
				return err
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "upsertUsers", Method: http.MethodPost, Path: "/v1/users", Tags: tags,
		Summary: "Create or replace up to 100 users"},
		func(ctx context.Context, c *Caller, in *upsertUsersIn) (*usersOut, error) {
			list := make([]users.Input, 0, len(in.Body.Users))
			for _, u := range in.Body.Users {
				list = append(list, u.toInput())
			}
			out := &usersOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				got, err := users.Upsert(ctx, c.App.ID(), list)
				for _, u := range got {
					out.Body.Users = append(out.Body.Users, userView(u))
				}
				return err
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "getUser", Method: http.MethodGet, Path: "/v1/users/{user_id}", Tags: tags,
		Summary: "Get a user"},
		func(ctx context.Context, c *Caller, in *UserPath) (*userOut, error) {
			var u *users.User
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				u, err = users.Get(ctx, c.App.ID(), ids.UserID(in.UserID))
				return err
			})
			if err != nil {
				return nil, err
			}
			return &userOut{Body: userView(u)}, nil
		})
	handle(s, api, needServer, huma.Operation{OperationID: "updateUser", Method: http.MethodPatch, Path: "/v1/users/{user_id}", Tags: tags,
		Summary: "Change only the given fields of a user"},
		func(ctx context.Context, c *Caller, in *updateUserIn) (*userOut, error) {
			b := in.Body
			body := UserInput{ID: in.UserID, Name: b.Name, Image: b.Image, Role: b.Role, Custom: b.Custom, Email: b.Email, Locale: b.Locale, Invisible: b.Invisible}
			var u *users.User
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				u, err = users.Update(ctx, c.App.ID(), body.toInput())
				return err
			})
			if err != nil {
				return nil, err
			}
			return &userOut{Body: userView(u)}, nil
		})
	for _, a := range []struct {
		id, path, summary string
		fn                func(context.Context, *Caller, ids.UserID) (*users.User, error)
	}{
		{"deactivateUser", "deactivate", "Stop a user from using the app", func(ctx context.Context, c *Caller, id ids.UserID) (*users.User, error) {
			return users.Deactivate(ctx, c.App.ID(), id)
		}},
		{"reactivateUser", "reactivate", "Restore a deactivated user", func(ctx context.Context, c *Caller, id ids.UserID) (*users.User, error) {
			return users.Reactivate(ctx, c.App.ID(), id)
		}},
		{"revokeUserTokens", "revoke-tokens", "Make the user's tokens issued before now invalid", func(ctx context.Context, c *Caller, id ids.UserID) (*users.User, error) {
			return users.RevokeTokens(ctx, c.App.ID(), id)
		}},
	} {
		a := a
		handle(s, api, needServer, huma.Operation{OperationID: a.id, Method: http.MethodPost, Path: "/v1/users/{user_id}/" + a.path, Tags: tags, Summary: a.summary},
			func(ctx context.Context, c *Caller, in *UserPath) (*userOut, error) {
				var u *users.User
				err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
					var err error
					u, err = a.fn(ctx, c, ids.UserID(in.UserID))
					return err
				})
				if err != nil {
					return nil, err
				}
				return &userOut{Body: userView(u)}, nil
			})
	}
	handle(s, api, needServer, huma.Operation{OperationID: "getUserContacts", Method: http.MethodGet, Path: "/v1/users/{user_id}/contacts", Tags: tags,
		Summary: "Get the users whom a user may start a channel with"},
		func(ctx context.Context, c *Caller, in *UserPath) (*contactsOut, error) {
			return s.contacts(ctx, c, ids.UserID(in.UserID), nil)
		})
	handle(s, api, needServer, huma.Operation{OperationID: "setUserContacts", Method: http.MethodPut, Path: "/v1/users/{user_id}/contacts", Tags: tags,
		Summary: "Replace the users whom a user may start a channel with"},
		func(ctx context.Context, c *Caller, in *setContactsIn) (*contactsOut, error) {
			list := make([]ids.UserID, 0, len(in.Body.UserIDs))
			for _, raw := range in.Body.UserIDs {
				id, err := ids.ParseUserID(raw)
				if err != nil {
					return nil, NewProblem("validation_failed", "a user_id is not valid", "user_ids")
				}
				list = append(list, id)
			}
			return s.contacts(ctx, c, ids.UserID(in.UserID), list)
		})
	handle(s, api, needUser, huma.Operation{OperationID: "getMe", Method: http.MethodGet, Path: "/v1/me", Tags: tags,
		Summary: "Get the user of the token"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*meOut, error) {
			out := &meOut{}
			out.Body.User = disclosure.ResolveApp(channels.Profile(c.User))
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				if out.Body.TotalUnread, _, err = unreadTotal(ctx, c); err != nil {
					return err
				}
				out.Body.UnseenNotifications, out.Body.UnreadNotifications, err = notifications.Counts(ctx, c.App.ID(), c.UserID)
				return err
			})
			return out, err
		})
}

// contacts replaces the contact list when set is not nil, then returns the list.
func (s *Server) contacts(ctx context.Context, c *Caller, user ids.UserID, set []ids.UserID) (*contactsOut, error) {
	out := &contactsOut{}
	err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
		var list []ids.UserID
		var err error
		if set != nil {
			list, err = users.SetContacts(ctx, c.App.ID(), user, set)
		} else {
			list, err = users.Contacts(ctx, c.App.ID(), user)
		}
		if err != nil {
			return err
		}
		found, err := users.GetMany(ctx, c.App.ID(), list)
		if err != nil {
			return err
		}
		out.Body.Contacts = make([]disclosure.ParticipantRef, 0, len(list))
		for _, id := range list {
			if u := found[id]; u != nil {
				out.Body.Contacts = append(out.Body.Contacts, disclosure.ResolveApp(channels.Profile(u)))
			}
		}
		return nil
	})
	return out, err
}
