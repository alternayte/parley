package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/alternayte/drel"
	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/timeline"
)

type syncIn struct {
	Body struct {
		ChannelCIDs []string `json:"channel_cids" maxItems:"100" doc:"The channels to sync. Channels where the caller is not a member give nothing."`
		Cursor      string   `json:"cursor" minLength:"1" maxLength:"4096" doc:"The cursor of connection.ok or of the previous sync"`
	}
}

type syncOut struct{ Body timeline.SyncResult }

// Inbox is the summary of a user's unread state (§7.4).
type Inbox struct {
	TotalUnreadCount    int                    `json:"total_unread_count" doc:"Unread messages in channels that are not muted, at most 999"`
	UnreadChannels      int                    `json:"unread_channels" doc:"Channels that are not muted and have unread messages"`
	UnseenNotifications int                    `json:"unseen_notifications" doc:"Notifications that are not seen and not read"`
	UnreadNotifications int                    `json:"unread_notifications" doc:"Notifications that are not read"`
	Channels            []timeline.ChannelItem `json:"channels" doc:"The 20 channels with the newest messages that the caller can see"`
}

func (Inbox) parleyPayload() {}

type inboxOut struct{ Body Inbox }

func (s *Server) syncRoutes(api huma.API) {
	tags := []string{"Channels"}
	handle(s, api, needUser, huma.Operation{OperationID: "sync", Method: http.MethodPost, Path: "/v1/sync", Tags: tags,
		Summary: "Get the events that the caller missed since a cursor",
		Description: "Returns the missed events of the given channels and the caller's own user events, in order, rendered for " +
			"the caller, and a new cursor. A cursor older than 30 days or more than 10,000 events behind gives resync_required."},
		func(ctx context.Context, c *Caller, in *syncIn) (*syncOut, error) {
			var out *timeline.SyncResult
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				out, err = timeline.Sync(ctx, s.Keys, c.App.ID(), c.Viewer(), in.Body.ChannelCIDs, in.Body.Cursor)
				return err
			}, drel.WithReadOnly())
			if errors.Is(err, timeline.ErrInvalid) {
				return nil, NewProblem("validation_failed", err.Error(), "cursor")
			}
			if err != nil {
				return nil, err
			}
			return &syncOut{Body: *out}, nil
		})
	handle(s, api, needUser, huma.Operation{OperationID: "getInbox", Method: http.MethodGet, Path: "/v1/inbox", Tags: tags,
		Summary: "Get the unread totals and the newest channels of the caller"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*inboxOut, error) {
			out := &inboxOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				out.Body.TotalUnreadCount, out.Body.UnreadChannels, err = unreadTotal(ctx, c)
				if err != nil {
					return err
				}
				if out.Body.UnseenNotifications, out.Body.UnreadNotifications, err = notifications.Counts(ctx, c.App.ID(), c.UserID); err != nil {
					return err
				}
				page, err := timeline.List(ctx, s.Keys, c.App.ID(), c.Viewer(), timeline.Filter{Sort: timeline.SortLastVisible, Limit: 20})
				if err != nil {
					return err
				}
				out.Body.Channels = page.Items
				return nil
			}, drel.WithReadOnly())
			return out, err
		})
}
