package app

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/privacy"
)

// HoldBody is the reason of a legal hold change.
type HoldBody struct {
	ReasonCode string `json:"reason_code,omitempty" maxLength:"64" pattern:"^[a-z0-9_]*$" doc:"A short plain code, for example litigation. Default legal."`
	Reason     string `json:"reason,omitempty" maxLength:"2000" doc:"Free text. In record channels it is stored encrypted."`
}

func (b HoldBody) reason() privacy.Reason {
	code := b.ReasonCode
	if code == "" {
		code = "legal"
	}
	return privacy.Reason{Code: code, Text: b.Reason}
}

type channelHoldIn struct {
	ChannelPath
	Body HoldBody
}

type userHoldIn struct {
	UserPath
	Body HoldBody
}

// HoldState is the legal hold of a channel or a user after a change.
type HoldState struct {
	Held    bool `json:"held"`
	Changed bool `json:"changed" doc:"False when the hold was already in this state"`
}

type holdOut struct{ Body HoldState }

type deleteUserIn struct {
	UserPath
	Mode string `query:"mode" enum:"hard,anonymize," doc:"hard deletes the user's data; anonymize keeps standard messages under a tombstone ID. Default: the app setting on_user_delete."`
}

// ErasureView is an erasure request. It names the user only by a keyed hash (§16).
type ErasureView struct {
	ID              string   `json:"id"`
	Status          string   `json:"status" enum:"erasing,pending_hold,done"`
	Mode            string   `json:"mode" enum:"hard,anonymize"`
	UserHold        bool     `json:"user_hold" doc:"The user is under a legal hold: the whole delete waits for the release"`
	ChannelsWaiting []string `json:"channels_waiting" doc:"Record channels under a legal hold where the user's content waits"`
}

func erasureView(r *privacy.Request) ErasureView {
	return ErasureView{ID: r.ID.String(), Status: r.Status, Mode: r.Mode, UserHold: r.Whole, ChannelsWaiting: append([]string{}, r.Waiting...)}
}

type erasureOut struct{ Body ErasureView }

// ErasureList is the erasure requests of an app, newest first.
type ErasureList struct {
	Requests []ErasureView `json:"requests"`
}

type erasureListOut struct{ Body ErasureList }

// dropObjects deletes upload objects after the commit that removed their rows or keys.
func (s *Server) dropObjects(ctx context.Context, keys []string) {
	for _, k := range keys {
		if err := s.Store.Delete(context.WithoutCancel(ctx), k); err != nil {
			s.Log.Warn("delete upload object", "error", err)
		}
	}
}

// eraseWaiting runs the erasures that waited for a channel hold, or for a user hold when cid is empty.
func (s *Server) eraseWaiting(ctx context.Context, app uuid.UUID, cid string, user ids.UserID, actor string) error {
	hash := ""
	if user != "" {
		if err := s.DB.InApp(ctx, app, func(ctx context.Context) error {
			var err error
			hash, err = privacy.UserHash(ctx, s.Keys, app, user)
			return err
		}); err != nil {
			return err
		}
	}
	var list []*privacy.Request
	if err := s.DB.InApp(ctx, app, func(ctx context.Context) error {
		var err error
		list, err = privacy.Waiting(ctx, app, cid, hash)
		return err
	}); err != nil {
		return err
	}
	for _, r := range list {
		id := r.ID
		if r.Whole {
			// The user hold is gone: the delete runs now, as a new request.
			var objects []string
			if err := s.DB.InApp(ctx, app, func(ctx context.Context) error {
				nr, objs, err := privacy.DeleteUser(ctx, s.Keys, app, user, r.Mode, actor)
				if err != nil {
					return err
				}
				objects, id = objs, nr.ID
				return privacy.Close(ctx, app, r.ID)
			}); err != nil {
				return err
			}
			s.dropObjects(ctx, objects)
		}
		objects, err := privacy.Process(ctx, s.DB.InAppFunc(app), s.Keys, app, id)
		s.dropObjects(ctx, objects)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) privacyRoutes(api huma.API) {
	tags := []string{"Records"}
	for _, on := range []bool{true, false} {
		method, id, summary := http.MethodPost, "setChannelLegalHold", "Set a legal hold on a channel"
		if !on {
			method, id, summary = http.MethodDelete, "releaseChannelLegalHold", "Release the legal hold of a channel; waiting erasures run"
		}
		handle(s, api, needAppCaller, huma.Operation{OperationID: id, Method: method, Path: "/v1/channels/{type}/{id}/legal-hold",
			Tags: tags, Summary: summary},
			func(ctx context.Context, c *Caller, in *channelHoldIn) (*holdOut, error) {
				changed := false
				err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
					if _, err := loadChannel(ctx, c, in.cid(), channeltypes.LegalHold); err != nil {
						return err
					}
					var err error
					changed, err = privacy.SetChannelHold(ctx, s.Keys, s.Anchor, c.App.ID(), in.cid(), c.Actor(), on, in.Body.reason())
					return err
				})
				if err != nil {
					return nil, err
				}
				if !on && changed {
					if err := s.eraseWaiting(ctx, c.App.ID(), string(in.cid()), "", c.Actor()); err != nil {
						return nil, err
					}
				}
				return &holdOut{Body: HoldState{Held: on, Changed: changed}}, nil
			})
		method, id, summary = http.MethodPost, "setUserLegalHold", "Set a legal hold on a user"
		if !on {
			method, id, summary = http.MethodDelete, "releaseUserLegalHold", "Release the legal hold of a user; a waiting delete runs"
		}
		handle(s, api, needServer, huma.Operation{OperationID: id, Method: method, Path: "/v1/users/{user_id}/legal-hold",
			Tags: tags, Summary: summary},
			func(ctx context.Context, c *Caller, in *userHoldIn) (*holdOut, error) {
				changed := false
				err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
					var err error
					changed, err = privacy.SetUserHold(ctx, s.Keys, s.Anchor, c.App.ID(), ids.UserID(in.UserID), c.Actor(), on, in.Body.reason())
					return err
				})
				if err != nil {
					return nil, err
				}
				if !on && changed {
					if err := s.eraseWaiting(ctx, c.App.ID(), "", ids.UserID(in.UserID), c.Actor()); err != nil {
						return nil, err
					}
				}
				return &holdOut{Body: HoldState{Held: on, Changed: changed}}, nil
			})
	}
	handle(s, api, needServer, huma.Operation{OperationID: "deleteUser", Method: http.MethodDelete, Path: "/v1/users/{user_id}",
		Tags: []string{"Users"}, Summary: "Delete or anonymize a user and erase the user's record content",
		Description: "Standard data changes at once. Record content in channels under a legal hold waits until the hold is released. " +
			"Under a user hold the whole delete waits."},
		func(ctx context.Context, c *Caller, in *deleteUserIn) (*erasureOut, error) {
			mode := in.Mode
			if mode == "" {
				mode = privacy.ModeHard
				if c.App.Settings.OnUserDelete == "anonymize" {
					mode = privacy.ModeAnonymize
				}
			}
			var req *privacy.Request
			var objects []string
			if err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				req, objects, err = privacy.DeleteUser(ctx, s.Keys, c.App.ID(), ids.UserID(in.UserID), mode, c.Actor())
				return err
			}); err != nil {
				return nil, err
			}
			s.dropObjects(ctx, objects)
			more, err := privacy.Process(ctx, s.DB.InAppFunc(c.App.ID()), s.Keys, c.App.ID(), req.ID)
			s.dropObjects(ctx, more)
			if err != nil {
				return nil, err
			}
			var out *erasureOut
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				r, err := privacy.Get(ctx, c.App.ID(), req.ID)
				if err == nil {
					out = &erasureOut{Body: erasureView(r)}
				}
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "listErasureRequests", Method: http.MethodGet, Path: "/v1/erasure-requests",
		Tags: tags, Summary: "List the erasure requests of the app (a server token or an auditor)"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*erasureListOut, error) {
			if !c.auditor() {
				return nil, NewProblem("forbidden", "only a server token or an auditor reads erasure requests", "")
			}
			out := &erasureListOut{Body: ErasureList{Requests: []ErasureView{}}}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := privacy.List(ctx, c.App.ID(), 200)
				for _, r := range list {
					out.Body.Requests = append(out.Body.Requests, erasureView(r))
				}
				return err
			})
			return out, err
		})
}
