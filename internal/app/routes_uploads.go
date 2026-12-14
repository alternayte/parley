package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
)

type uploadIn struct {
	ChannelPath
	Name   string `query:"name" maxLength:"1024" doc:"The original file name. Parley sniffs the type from the content, not from the name."`
	UserID string `query:"user_id" maxLength:"255" doc:"With a server token: the uploader"`
	body   io.Reader
}

// Resolve keeps the request body as a stream: an upload can be larger than the API body limit.
func (u *uploadIn) Resolve(hc huma.Context) []error {
	u.body = hc.BodyReader()
	return nil
}

// UploadView is an upload as its uploader sees it.
type UploadView struct {
	ID        string    `json:"id"`
	CID       string    `json:"cid"`
	Name      string    `json:"name"`
	MIME      string    `json:"mime"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	Scrub     string    `json:"scrub" enum:"pending,done,refused,not_needed"`
	URL       string    `json:"url" doc:"The download route"`
	CreatedAt time.Time `json:"created_at"`
}

func (UploadView) parleyPayload() {}

type uploadOut struct{ Body UploadView }

func uploadView(u *files.Upload) UploadView {
	return UploadView{ID: u.ID().String(), CID: u.CID, Name: u.DisplayName, MIME: u.MIME, Size: u.Size, SHA256: u.SHA256,
		Scrub: u.Scrub, URL: "/v1/uploads/" + u.ID().String(), CreatedAt: u.CreatedAt()}
}

type downloadIn struct {
	UploadID string `path:"upload_id" format:"uuid"`
}

// Uploads per user per minute (Appendix B.1).
const uploadsPeriod = time.Minute

func (s *Server) uploadRoutes(api huma.API) {
	tags := []string{"Files"}
	binary := &huma.Schema{Type: "string", Format: "binary"}
	handle(s, api, needAppCaller, huma.Operation{OperationID: "uploadFile", Method: http.MethodPost, Path: "/v1/channels/{type}/{id}/uploads",
		Tags: tags, Summary: "Upload a file to a channel",
		Description: "Send the file bytes as the body. The channel type sets the size limit (max_file_size) and the allowed types " +
			"(allowed_mime_types). Attach the upload to a message with its ID.",
		RequestBody: &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/octet-stream": {Schema: binary}}}},
		func(ctx context.Context, c *Caller, in *uploadIn) (*uploadOut, error) {
			if c.Kind == KindUser {
				if p := s.rateLimit("upload:"+c.App.ID().String()+":"+string(c.UserID), c.App.Settings.Limits.UploadsPerMinute, uploadsPeriod); p != nil {
					return nil, p
				}
			}
			uploader := c.UserID
			if c.AsServer() && in.UserID != "" {
				uploader = ids.UserID(in.UserID)
			} else if !c.AsServer() && in.UserID != "" && ids.UserID(in.UserID) != c.UserID {
				return nil, NewProblem("forbidden", "user_id must be the caller", "user_id")
			}
			var cfg channeltypes.Config
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				ch, err := loadChannel(ctx, c, in.cid(), channeltypes.UploadFile)
				if err != nil {
					return err
				}
				ct, err := channeltypes.Get(ctx, c.App.ID(), ch.Type)
				if err != nil {
					return err
				}
				if !ct.Config.Features.Uploads {
					return NewProblem("forbidden", "uploads are off for this channel type", "")
				}
				cfg = ct.Config
				return nil
			})
			if err != nil {
				return nil, err
			}
			fin := files.SaveInput{AppID: c.App.ID(), CID: in.cid(), UserID: uploader, Name: in.Name, Body: in.body,
				MaxSize: cfg.MaxFileSize, Allowed: cfg.AllowedMIMETypes}
			rec, err := files.Receive(fin)
			if err != nil {
				return nil, err
			}
			defer rec.Close()
			id := uuid.New()
			if err := s.Store.Put(ctx, files.ObjectKey(c.App.ID(), id), rec.File, rec.Size, rec.MIME); err != nil {
				return nil, err
			}
			var out *files.Upload
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				out, err = files.Insert(ctx, fin, id, rec, files.ScrubNotNeeded)
				return err
			})
			if err != nil {
				_ = s.Store.Delete(context.WithoutCancel(ctx), files.ObjectKey(c.App.ID(), id))
				return nil, err
			}
			return &uploadOut{Body: uploadView(out)}, nil
		})

	type downloadOut struct {
		Location           string `header:"Location"`
		ContentType        string `header:"Content-Type"`
		ContentDisposition string `header:"Content-Disposition"`
		CacheControl       string `header:"Cache-Control"`
		XContentTypeOpts   string `header:"X-Content-Type-Options"`
		Body               func(huma.Context)
	}
	handle(s, api, needAppCaller, huma.Operation{OperationID: "downloadFile", Method: http.MethodGet, Path: "/v1/uploads/{upload_id}",
		Tags: tags, Summary: "Download an upload",
		Description: "A member of the upload's channel gets the file. With S3 storage the answer is a redirect (302) to a URL " +
			"that works for 5 minutes.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The file", Content: map[string]*huma.MediaType{"application/octet-stream": {Schema: binary}}},
			"302": {Description: "A presigned URL of the object store, valid for 5 minutes"},
		}},
		func(ctx context.Context, c *Caller, in *downloadIn) (*downloadOut, error) {
			id, err := uuid.Parse(in.UploadID)
			if err != nil {
				return nil, files.ErrNotFound
			}
			var u *files.Upload
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				if u, err = files.Get(ctx, c.App.ID(), id); err != nil {
					return err
				}
				ch, err := loadChannel(ctx, c, ids.CID(u.CID), channeltypes.ReadChannel)
				if err != nil {
					return files.ErrNotFound // a non-member learns nothing about the upload
				}
				if ch.PolicyVersionID != nil && !c.AsServer() && (u.UserID == nil || ids.UserID(*u.UserID) != c.UserID) {
					view, err := channels.View(ctx, s.Keys, ch)
					if err != nil {
						return err
					}
					ok, err := messages.UploadVisible(ctx, c.App.ID(), view, c.UserID, u.CID, u.ID())
					if err != nil {
						return err
					}
					if !ok {
						return files.ErrNotFound // outside the audience of its message (§9.7)
					}
				}
				if !u.Attachable() && (u.UserID == nil || ids.UserID(*u.UserID) != c.UserID) && !c.AsServer() {
					return files.ErrNotFound
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			out := &downloadOut{ContentType: u.MIME, ContentDisposition: files.Disposition(u.DisplayName),
				CacheControl: "private, no-store", XContentTypeOpts: "nosniff"}
			if link, err := s.Store.Presign(ctx, u.ObjectKey, u.DisplayName); err != nil {
				return nil, err
			} else if link != "" {
				return &downloadOut{Location: link, CacheControl: "private, no-store",
					Body: func(hc huma.Context) { hc.SetStatus(http.StatusFound) }}, nil
			}
			obj, err := s.Store.Get(ctx, u.ObjectKey)
			if errors.Is(err, files.ErrNoObject) {
				return nil, files.ErrNotFound
			}
			if err != nil {
				return nil, err
			}
			out.Body = func(hc huma.Context) {
				defer obj.Close()
				hc.SetStatus(http.StatusOK)
				_, _ = io.Copy(hc.BodyWriter(), obj)
			}
			return out, nil
		})
}
