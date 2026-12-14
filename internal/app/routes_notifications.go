package app

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/alternayte/drel"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/render"
)

var categoryPattern = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

// NotificationCreate is a server request that notifies one or more users (§13.1).
type NotificationCreate struct {
	UserIDs     []string        `json:"user_ids" minItems:"1" maxItems:"1000" doc:"The recipients"`
	Category    string          `json:"category" minLength:"1" maxLength:"64" pattern:"^[a-z0-9_.-]+$" doc:"Users turn categories on and off in their preferences"`
	Title       string          `json:"title" minLength:"1" maxLength:"200"`
	Body        string          `json:"body,omitempty" maxLength:"2000"`
	URL         string          `json:"url,omitempty" maxLength:"2048" doc:"A link that the client opens"`
	Data        json.RawMessage `json:"data,omitempty" parley:"opaque" doc:"Customer data, at most 5 KB"`
	ActorUserID string          `json:"actor_user_id,omitempty" maxLength:"255" doc:"The user who caused the notification"`
	CID         string          `json:"cid,omitempty" maxLength:"130" doc:"The channel of the notification. With cid, the actor renders through that channel's view for each recipient; without it, at full. A notification about a policy channel must set cid."`
	GroupKey    string          `json:"group_key,omitempty" maxLength:"128" doc:"A new notification with the same key replaces the recipient's unread one"`
	ExpiresAt   *time.Time      `json:"expires_at,omitempty" doc:"Default: 90 days after the create"`
}

// NotificationCreated tells the server what the create did.
type NotificationCreated struct {
	Created int      `json:"created" doc:"Notifications stored"`
	Missing []string `json:"missing" doc:"Recipients that do not exist or are deleted: they get nothing"`
}

type notificationCreateIn struct{ Body NotificationCreate }

type notificationCreateOut struct{ Body NotificationCreated }

type notificationListIn struct {
	Category string `query:"category" maxLength:"64"`
	Unread   bool   `query:"unread" doc:"Only notifications that are not read"`
	Cursor   string `query:"cursor" maxLength:"256"`
	Limit    int    `query:"limit" minimum:"0" maximum:"100" doc:"At most 100; default 30"`
}

// NotificationPage is a page of the caller's notifications, newest first.
type NotificationPage struct {
	Notifications []render.Notification `json:"notifications"`
	Next          string                `json:"next,omitempty" doc:"The cursor of the next page"`
}

func (NotificationPage) parleyPayload() {}

type notificationListOut struct{ Body NotificationPage }

// NotificationMark selects notifications of the caller.
type NotificationMark struct {
	IDs []string `json:"ids,omitempty" maxItems:"100" doc:"The notifications to mark"`
	All bool     `json:"all,omitempty" doc:"Mark every notification of the caller"`
}

type notificationMarkIn struct{ Body NotificationMark }

type notificationPath struct {
	NotificationID string `path:"notification_id" format:"uuid"`
}

// NotificationPref is the delivery choice of the caller for one category.
type NotificationPref struct {
	Category string `json:"category" minLength:"1" maxLength:"64" pattern:"^[a-z0-9_.-]+$" doc:"A notification category, or messages for chat messages (push and email digests)"`
	InApp    bool   `json:"in_app"`
	Push     bool   `json:"push"`
	Email    bool   `json:"email"`
}

// NotificationPrefs holds the stored preferences of the caller. A category that is not listed has every channel on.
type NotificationPrefs struct {
	Preferences []NotificationPref `json:"preferences" maxItems:"100"`
}

type notificationPrefsIn struct{ Body NotificationPrefs }

type notificationPrefsOut struct{ Body NotificationPrefs }

func (m NotificationMark) list() ([]uuid.UUID, error) {
	if m.All == (len(m.IDs) > 0) {
		return nil, NewProblem("validation_failed", "give ids or all: true", "ids")
	}
	out := make([]uuid.UUID, 0, len(m.IDs))
	for _, raw := range m.IDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, NewProblem("validation_failed", "an ID is not a notification ID", "ids")
		}
		out = append(out, id)
	}
	return out, nil
}

func (s *Server) notificationRoutes(api huma.API) {
	tags := []string{"Notifications"}
	handle(s, api, needServer, huma.Operation{OperationID: "createNotifications", Method: http.MethodPost, Path: "/v1/notifications",
		Tags: tags, DefaultStatus: http.StatusCreated, Summary: "Notify up to 1,000 users"},
		func(ctx context.Context, c *Caller, in *notificationCreateIn) (*notificationCreateOut, error) {
			out := &notificationCreateOut{Body: NotificationCreated{Missing: []string{}}}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				res, err := s.createNotifications(ctx, c.App.ID(), in.Body)
				out.Body.Created = res.Created
				for _, u := range res.Missing {
					out.Body.Missing = append(out.Body.Missing, string(u))
				}
				return err
			})
			return out, err
		})
	handle(s, api, needUser, huma.Operation{OperationID: "listNotifications", Method: http.MethodGet, Path: "/v1/notifications",
		Tags: tags, Summary: "List the caller's notifications, newest first"},
		func(ctx context.Context, c *Caller, in *notificationListIn) (*notificationListOut, error) {
			out := &notificationListOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, next, err := notifications.List(ctx, c.App.ID(), c.UserID, notifications.Filter{Category: in.Category,
					Unread: in.Unread, Cursor: in.Cursor, Limit: in.Limit})
				if err != nil {
					return err
				}
				out.Body.Notifications, err = render.Notifications(ctx, s.Keys, c.App.ID(), render.Viewer{UserID: c.UserID}, list)
				out.Body.Next = next
				return err
			}, drel.WithReadOnly())
			return out, err
		})
	handle(s, api, needUser, huma.Operation{OperationID: "markNotificationsRead", Method: http.MethodPost, Path: "/v1/notifications/read",
		Tags: tags, Summary: "Mark notifications of the caller as read"},
		func(ctx context.Context, c *Caller, in *notificationMarkIn) (*struct{}, error) {
			list, err := in.Body.list()
			if err != nil {
				return nil, err
			}
			return nil, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				return notifications.MarkRead(ctx, c.App.ID(), c.UserID, list)
			})
		})
	handle(s, api, needUser, huma.Operation{OperationID: "markNotificationsSeen", Method: http.MethodPost, Path: "/v1/notifications/seen",
		Tags: tags, Summary: "Mark notifications of the caller as seen", Description: "Seen notifications leave the unseen count of the inbox. They stay unread."},
		func(ctx context.Context, c *Caller, in *notificationMarkIn) (*struct{}, error) {
			list, err := in.Body.list()
			if err != nil {
				return nil, err
			}
			return nil, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				return notifications.MarkSeen(ctx, c.App.ID(), c.UserID, list)
			})
		})
	handle(s, api, needUser, huma.Operation{OperationID: "deleteNotification", Method: http.MethodDelete,
		Path: "/v1/notifications/{notification_id}", Tags: tags, DefaultStatus: http.StatusNoContent, Summary: "Delete a notification of the caller"},
		func(ctx context.Context, c *Caller, in *notificationPath) (*struct{}, error) {
			id, _ := uuid.Parse(in.NotificationID)
			return nil, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				return notifications.Delete(ctx, c.App.ID(), c.UserID, id)
			})
		})
	handle(s, api, needUser, huma.Operation{OperationID: "getNotificationPreferences", Method: http.MethodGet,
		Path: "/v1/notification-preferences", Tags: tags, Summary: "Get the caller's notification preferences"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*notificationPrefsOut, error) {
			out := &notificationPrefsOut{Body: NotificationPrefs{Preferences: []NotificationPref{}}}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := notifications.Prefs(ctx, c.App.ID(), c.UserID)
				for _, p := range list {
					out.Body.Preferences = append(out.Body.Preferences, NotificationPref(p))
				}
				return err
			}, drel.WithReadOnly())
			return out, err
		})
	handle(s, api, needUser, huma.Operation{OperationID: "setNotificationPreferences", Method: http.MethodPut,
		Path: "/v1/notification-preferences", Tags: tags, Summary: "Set notification preferences of the caller",
		Description: "Stores the listed categories. Categories that the list does not name keep their state."},
		func(ctx context.Context, c *Caller, in *notificationPrefsIn) (*notificationPrefsOut, error) {
			out := &notificationPrefsOut{Body: NotificationPrefs{Preferences: []NotificationPref{}}}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				set := make([]notifications.Pref, len(in.Body.Preferences))
				for i, p := range in.Body.Preferences {
					set[i] = notifications.Pref(p)
				}
				if err := notifications.SetPrefs(ctx, c.App.ID(), c.UserID, set); err != nil {
					return err
				}
				list, err := notifications.Prefs(ctx, c.App.ID(), c.UserID)
				for _, p := range list {
					out.Body.Preferences = append(out.Body.Preferences, NotificationPref(p))
				}
				return err
			})
			return out, err
		})
}

// createNotifications checks a create request and stores it in the app transaction of ctx. The server API and
// ingest (notification.create) share it.
func (s *Server) createNotifications(ctx context.Context, appID uuid.UUID, b NotificationCreate) (notifications.Result, error) {
	switch {
	case !categoryPattern.MatchString(b.Category):
		return notifications.Result{}, NewProblem("validation_failed", "category needs 1 to 64 characters of a-z, 0-9, _, . and -", "category")
	case b.Title == "" || len(b.Title) > 200:
		return notifications.Result{}, NewProblem("validation_failed", "title needs 1 to 200 characters", "title")
	case len(b.Body) > 2000:
		return notifications.Result{}, NewProblem("validation_failed", "body holds at most 2,000 characters", "body")
	case len(b.UserIDs) == 0 || len(b.UserIDs) > notifications.MaxRecipients:
		return notifications.Result{}, NewProblem("validation_failed", "give 1 to 1,000 user IDs", "user_ids")
	}
	if len(b.Data) > 5<<10 {
		return notifications.Result{}, NewProblem("validation_failed", "data holds at most 5 KB", "data")
	}
	if len(b.Data) > 0 {
		var obj map[string]any
		if json.Unmarshal(b.Data, &obj) != nil {
			return notifications.Result{}, NewProblem("validation_failed", "data must be a JSON object", "data")
		}
	}
	in := notifications.Input{Category: b.Category, Title: b.Title, Body: b.Body, URL: b.URL, Data: b.Data,
		ActorUserID: ids.UserID(b.ActorUserID), GroupKey: b.GroupKey, ExpiresAt: b.ExpiresAt}
	for _, u := range b.UserIDs {
		in.UserIDs = append(in.UserIDs, ids.UserID(u))
	}
	if b.CID != "" {
		typ, id := channels.SplitCID(b.CID)
		cid, err := ids.NewCID(typ, id)
		if err != nil {
			return notifications.Result{}, NewProblem("validation_failed", "cid is not a channel ID", "cid")
		}
		if _, err := channels.Get(ctx, appID, cid); err != nil {
			return notifications.Result{}, err
		}
		in.CID = cid
	}
	if b.ExpiresAt != nil && !b.ExpiresAt.After(time.Now()) {
		return notifications.Result{}, NewProblem("validation_failed", "expires_at is in the past", "expires_at")
	}
	return notifications.Create(ctx, appID, in)
}
