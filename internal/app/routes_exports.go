package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/privacy"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/records/export"
	"github.com/alternayte/parley/internal/users"
)

// ExportBody asks for a transcript export (§10.5).
type ExportBody struct {
	View          string `json:"view,omitempty" enum:"full,member," doc:"full (a server token or an auditor) or member (with as_user). Default: member with as_user, else full."`
	IncludeRecord bool   `json:"include_record,omitempty" doc:"With view full in a record channel: add the raw record log and the anchors"`
}

type exportIn struct {
	ChannelPath
	AsUser
	Body ExportBody
}

// ExportView is the state of an export job. The download link works for 1 hour after the job is done.
type ExportView struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind" enum:"channel,user"`
	CID       string     `json:"cid,omitempty"`
	View      string     `json:"view" enum:"full,member,user"`
	Status    string     `json:"status" enum:"pending,done,failed"`
	Download  string     `json:"download,omitempty" doc:"A signed URL; present when the job is done and the link has not expired"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Error     string     `json:"error,omitempty"`
}

type exportOut struct{ Body ExportView }

type exportIDIn struct {
	ExportID string `path:"export_id"`
}

type exportDownloadIn struct {
	AppID    string `path:"app_id"`
	ExportID string `path:"export_id"`
	Expires  int64  `query:"expires"`
	Sig      string `query:"sig"`
}

type exportDownloadOut struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	CacheControl       string `header:"Cache-Control"`
	Body               []byte
}

func (s *Server) exportView(ctx context.Context, r *export.Request) (ExportView, error) {
	v := ExportView{ID: r.ID.String(), Kind: r.Kind, CID: r.CID, View: r.View(), Status: r.Status, Error: r.Error}
	if r.Status == export.StatusDone && r.DoneAt != nil {
		exp := r.DoneAt.Add(export.LinkTTL)
		if time.Now().Before(exp) {
			link, err := export.Link(ctx, s.Keys, r.AppID, r.ID, exp)
			if err != nil {
				return v, err
			}
			v.Download, v.ExpiresAt = strings.TrimSuffix(s.Config.PublicURL, "/")+link, &exp
		}
	}
	return v, nil
}

// exportKey is the key that encrypts an export object at rest.
func (s *Server) exportKey(ctx context.Context, app uuid.UUID) ([]byte, error) {
	return s.Keys.Derive(ctx, app, "export_object")
}

// runExport builds one export, stores it encrypted, and marks it done or failed.
func (s *Server) runExport(ctx context.Context, app, id uuid.UUID) error {
	var zip []byte
	var buildErr error
	err := s.DB.InApp(ctx, app, func(ctx context.Context) error {
		r, err := export.Get(ctx, app, id)
		if err != nil || r.Status != export.StatusPending {
			return err
		}
		var profile []byte
		if r.Kind == export.KindUser {
			if profile, err = privacy.ProfileLine(ctx, app, ids.UserID(r.Viewer)); err != nil {
				buildErr = err
				return nil
			}
		}
		zip, buildErr = export.Build(ctx, s.Keys, r, profile)
		return nil
	})
	if err != nil || zip == nil && buildErr == nil {
		return err
	}
	key := ""
	if buildErr == nil {
		k, err := s.exportKey(ctx, app)
		if err != nil {
			return err
		}
		f, size, err := files.EncryptObject(k, app, id, bytes.NewReader(zip), int64(len(zip)))
		if err != nil {
			return err
		}
		defer f.Close()
		key = export.ObjectKey(app, id)
		if buildErr = s.Store.Put(ctx, key, f, size, "application/octet-stream"); buildErr != nil {
			key = ""
		}
	}
	if buildErr != nil {
		s.Log.Error("export failed", "export_id", id, "error", buildErr)
		buildErr = errors.New("the export failed; ask again")
	}
	return s.DB.InApp(ctx, app, func(ctx context.Context) error { return export.Finish(ctx, app, id, key, buildErr) })
}

// startExport runs an export in the background on this node. The exports job runs it when this node stops first.
func (s *Server) startExport(ctx context.Context, app, id uuid.UUID) {
	go func() {
		if err := s.runExport(context.WithoutCancel(ctx), app, id); err != nil {
			s.Log.Error("run export", "export_id", id, "error", err)
		}
	}()
}

func (s *Server) exportRoutes(api huma.API) {
	handle(s, api, needAppCaller, huma.Operation{OperationID: "exportChannel", Method: http.MethodPost, Path: "/v1/channels/{type}/{id}/export",
		Tags: []string{"Records"}, Summary: "Export the transcript of a channel as NDJSON and HTML in a ZIP",
		Description: "The export is a job: read its state with getExport. view full needs a server token or an auditor; " +
			"view member renders the channel as the member of as_user. Each export writes an audit row."},
		func(ctx context.Context, c *Caller, in *exportIn) (*exportOut, error) {
			full := in.Body.View == "full" || in.Body.View == "" && in.AsUser.AsUser == ""
			if full && in.AsUser.AsUser != "" || !full && in.AsUser.AsUser == "" {
				return nil, NewProblem("validation_failed", "view full takes no as_user; view member needs as_user", "view")
			}
			if !full && !c.AsServer() {
				return nil, NewProblem("forbidden", "an export as a member needs a server token", "as_user")
			}
			var r *export.Request
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				// view full: a server token, an auditor, or a user with the export_channel grant of the type.
				var ch *channels.Channel
				var err error
				if c.auditor() {
					ch, err = channels.Get(ctx, c.App.ID(), in.cid())
				} else {
					ch, err = loadChannel(ctx, c, in.cid(), channeltypes.ExportChannel)
				}
				if err != nil {
					return err
				}
				var viewer ids.UserID
				if !full {
					as, err := s.viewAs(ctx, c, in.AsUser, in.cid())
					if err != nil {
						return err
					}
					viewer = as.asUser
				}
				actor, err := s.readerActor(ctx, c, ch)
				if err != nil {
					return err
				}
				if r, err = export.Create(ctx, s.Keys, c.App.ID(), ch, full, viewer, in.Body.IncludeRecord, actor); err != nil {
					return err
				}
				if r.IncludeRecord {
					// The export carries an anchor over its head, for parley record verify --export.
					_, err = records.AnchorHead(ctx, c.App.ID(), r.CID, s.Anchor)
				}
				return err
			})
			if err != nil {
				return nil, err
			}
			s.startExport(ctx, c.App.ID(), r.ID)
			v, err := s.exportView(ctx, r)
			return &exportOut{Body: v}, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "exportUser", Method: http.MethodGet, Path: "/v1/users/{user_id}/export",
		Tags: []string{"Users"}, Summary: "Export a user's data as NDJSON",
		Description: "A job: the profile, memberships, the user's messages, reactions and uploads metadata. Other people appear " +
			"as the user saw them. Read the state with getExport."},
		func(ctx context.Context, c *Caller, in *UserPath) (*exportOut, error) {
			var r *export.Request
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if _, err := users.Get(ctx, c.App.ID(), ids.UserID(in.UserID)); err != nil {
					return err
				}
				var err error
				r, err = export.CreateUser(ctx, c.App.ID(), ids.UserID(in.UserID), c.Actor())
				return err
			})
			if err != nil {
				return nil, err
			}
			s.startExport(ctx, c.App.ID(), r.ID)
			v, err := s.exportView(ctx, r)
			return &exportOut{Body: v}, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getExport", Method: http.MethodGet, Path: "/v1/exports/{export_id}",
		Tags: []string{"Records"}, Summary: "Read the state of an export job and its download link"},
		func(ctx context.Context, c *Caller, in *exportIDIn) (*exportOut, error) {
			if !c.auditor() {
				return nil, NewProblem("forbidden", "only a server token or an auditor reads exports", "")
			}
			id, err := uuid.Parse(in.ExportID)
			if err != nil {
				return nil, export.ErrNotFound
			}
			var r *export.Request
			if err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				r, err = export.Get(ctx, c.App.ID(), id)
				return err
			}); err != nil {
				return nil, err
			}
			v, err := s.exportView(ctx, r)
			return &exportOut{Body: v}, err
		})
	handlePublic(s, api, huma.Operation{OperationID: "downloadExport", Method: http.MethodGet, Path: "/v1/exports/{app_id}/{export_id}/download",
		Tags: []string{"Records"}, Summary: "Download an export with its signed link",
		Responses: map[string]*huma.Response{"200": {Description: "The ZIP", Content: map[string]*huma.MediaType{"application/zip": {Schema: &huma.Schema{Type: "string", Format: "binary"}}}}}},
		func(ctx context.Context, in *exportDownloadIn) (*exportDownloadOut, error) {
			app, err1 := uuid.Parse(in.AppID)
			id, err2 := uuid.Parse(in.ExportID)
			if err1 != nil || err2 != nil {
				return nil, export.ErrBadLink
			}
			if err := export.CheckLink(ctx, s.Keys, app, id, in.Expires, in.Sig, time.Now()); err != nil {
				return nil, err
			}
			var r *export.Request
			if err := s.DB.InApp(ctx, app, func(ctx context.Context) error {
				var err error
				r, err = export.Get(ctx, app, id)
				return err
			}); err != nil {
				return nil, export.ErrBadLink
			}
			if r.ObjectKey == "" {
				return nil, export.ErrBadLink
			}
			obj, err := s.Store.Get(ctx, r.ObjectKey)
			if err != nil {
				return nil, export.ErrBadLink
			}
			defer obj.Close()
			k, err := s.exportKey(ctx, app)
			if err != nil {
				return nil, err
			}
			plain, err := files.DecryptReader(k, app, id, obj)
			if err != nil {
				return nil, err
			}
			body, err := io.ReadAll(plain)
			if err != nil {
				return nil, err
			}
			return &exportDownloadOut{ContentType: "application/zip", CacheControl: "private, no-store",
				ContentDisposition: `attachment; filename="parley-export-` + id.String() + `.zip"`, Body: body}, nil
		})
}
