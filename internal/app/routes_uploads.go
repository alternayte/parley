package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/modrules"
	"github.com/alternayte/parley/internal/records"
)

// putObject stores the body of an upload. A record upload is stored chunk-encrypted with the uploader's key.
func (s *Server) putObject(ctx context.Context, fin files.SaveInput, id uuid.UUID, body *files.Received) error {
	if fin.Record == nil {
		return s.Store.Put(ctx, files.ObjectKey(fin.AppID, id), body.File, body.Size, body.MIME)
	}
	sealed, size, err := files.EncryptObject(fin.Record.Key, fin.AppID, id, body.File, body.Size)
	if err != nil {
		return err
	}
	defer func() {
		sealed.Close()
		os.Remove(sealed.Name())
	}()
	return s.Store.Put(ctx, files.ObjectKey(fin.AppID, id), sealed, size, "application/octet-stream")
}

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
	ID          string        `json:"id"`
	CID         string        `json:"cid"`
	Name        string        `json:"name"`
	MIME        string        `json:"mime"`
	Size        int64         `json:"size"`
	SHA256      string        `json:"sha256"`
	Scrub       string        `json:"scrub" enum:"pending,done,refused,not_needed"`
	ScrubReport *files.Report `json:"scrub_report,omitempty" doc:"What the scrub removed. Only the uploader and auditors see it."`
	URL         string        `json:"url" doc:"The download route"`
	CreatedAt   time.Time     `json:"created_at"`
}

func (UploadView) parleyPayload() {}

type uploadOut struct{ Body UploadView }

func uploadView(u *files.Upload) UploadView {
	v := UploadView{ID: u.ID().String(), CID: u.CID, Name: u.DisplayName, MIME: u.MIME, Size: u.Size, SHA256: u.SHA256,
		Scrub: u.Scrub, URL: "/v1/uploads/" + u.ID().String(), CreatedAt: u.CreatedAt()}
	if r, ok := u.Report(); ok {
		v.ScrubReport = &r
	}
	return v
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
			var record *files.RecordKey
			policy := false
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				ch, err := loadChannel(ctx, c, in.cid(), channeltypes.UploadFile)
				if err != nil {
					return err
				}
				if !c.AsServer() {
					if err := modrules.CheckBan(ctx, uploader, ch.ID().CID); err != nil {
						return err
					}
				}
				policy = ch.PolicyVersionID != nil
				if ch.Record {
					// A record upload is encrypted with the uploader's content key (§10.1).
					subject, err := records.SubjectOf(ctx, s.Keys, c.App.ID(), string(in.cid()), uploader)
					if err != nil {
						return err
					}
					key, err := records.ContentKey(ctx, s.Keys, c.App.ID(), string(in.cid()), subject)
					if err != nil {
						return err
					}
					record = &files.RecordKey{Subject: subject, Key: key}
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
				MaxSize: cfg.MaxFileSize, Allowed: cfg.AllowedMIMETypes, Record: record}
			rec, err := files.Receive(fin)
			if err != nil {
				return nil, err
			}
			defer rec.Close()
			id := uuid.New()
			scrubber := files.ScrubberFor(rec.MIME, s.Tools)
			_, image := scrubber.(files.ImageScrubber)
			switch {
			case policy && scrubber == nil && (len(cfg.UnscrubbedTypes) == 0 || !files.Allowed(cfg.UnscrubbedTypes, rec.MIME)):
				// D-15, SI-06: a policy channel takes only files that Parley can clean, unless the type allows them.
				return nil, problemf("file_type_refused", "", "Parley cannot remove the metadata of %s files, and the channel type "+
					"does not list this type in unscrubbed_types", rec.MIME)
			case scrubber != nil && (policy || image && cfg.ScrubImages):
				return s.scrubUpload(ctx, c, fin, id, rec, scrubber)
			}
			if err := s.putObject(ctx, fin, id, rec); err != nil {
				return nil, err
			}
			var out *files.Upload
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				if out, err = files.Insert(ctx, fin, id, rec, files.ScrubNotNeeded); err != nil {
					return err
				}
				return files.OpenOne(ctx, s.Keys, c.App.ID(), out)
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
			var objectKey []byte
			name := ""
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				if u, err = files.Get(ctx, c.App.ID(), id); err != nil {
					return err
				}
				if err := files.OpenOne(ctx, s.Keys, c.App.ID(), u); err != nil {
					return err
				}
				if objectKey, err = files.ObjectKeyFor(ctx, s.Keys, u); err != nil {
					return err
				}
				name = u.DisplayName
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
					if view.Policy.Metadata.FileNames != "keep" {
						n, err := messages.UploadPosition(ctx, c.App.ID(), u.CID, u.ID())
						if err != nil {
							return err
						}
						name = files.ReplacedName(n, u.DisplayName, u.MIME)
					}
				}
				if !u.Attachable() && (u.UserID == nil || ids.UserID(*u.UserID) != c.UserID) && !c.AsServer() {
					return NewProblem("upload_not_ready", "the scrub of the upload is not done", "") // SI-06
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			out := &downloadOut{ContentType: u.MIME, ContentDisposition: files.Disposition(name),
				CacheControl: "private, no-store", XContentTypeOpts: "nosniff"}
			// A record upload is decrypted while it streams: it never gets a presigned URL.
			if objectKey == nil {
				link, err := s.Store.Presign(ctx, u.ObjectKey, name)
				if err != nil {
					return nil, err
				}
				if link != "" {
					return &downloadOut{Location: link, CacheControl: "private, no-store",
						Body: func(hc huma.Context) { hc.SetStatus(http.StatusFound) }}, nil
				}
			}
			obj, err := s.Store.Get(ctx, u.ObjectKey)
			if errors.Is(err, files.ErrNoObject) {
				return nil, files.ErrNotFound
			}
			if err != nil {
				return nil, err
			}
			var body io.Reader = obj
			if objectKey != nil {
				if body, err = files.DecryptReader(objectKey, c.App.ID(), u.ID(), obj); err != nil {
					obj.Close()
					return nil, err
				}
			}
			out.Body = func(hc huma.Context) {
				defer obj.Close()
				hc.SetStatus(http.StatusOK)
				_, _ = io.Copy(hc.BodyWriter(), body)
			}
			return out, nil
		})
}

// UploadReport is the scrub result of an upload: only the uploader and auditors read it (§11.1).
type UploadReport struct {
	ID           string        `json:"id"`
	OriginalName string        `json:"original_name"`
	Scrub        string        `json:"scrub" enum:"pending,done,refused,not_needed"`
	Report       *files.Report `json:"report,omitempty"`
}

type uploadReportOut struct{ Body UploadReport }

// auditor reports whether a caller reads as an auditor: a server token, or a dashboard app admin or auditor.
func (c *Caller) auditor() bool {
	return c.AsServer() || c.Kind == KindDashboard && c.AppRole == dashboard.RoleAppAuditor
}

func (s *Server) uploadReportRoute(api huma.API) {
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getUploadReport", Method: http.MethodGet, Path: "/v1/uploads/{upload_id}/report",
		Tags: []string{"Files"}, Summary: "Read the scrub report and the original name of an upload (the uploader and auditors only)"},
		func(ctx context.Context, c *Caller, in *downloadIn) (*uploadReportOut, error) {
			id, err := uuid.Parse(in.UploadID)
			if err != nil {
				return nil, files.ErrNotFound
			}
			var out *uploadReportOut
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				u, err := files.Get(ctx, c.App.ID(), id)
				if err != nil {
					return err
				}
				if err := files.OpenOne(ctx, s.Keys, c.App.ID(), u); err != nil {
					return err
				}
				if !c.auditor() && (u.UserID == nil || ids.UserID(*u.UserID) != c.UserID) {
					return files.ErrNotFound
				}
				if c.Kind == KindDashboard {
					if err := audit.App(ctx, c.App.ID(), c.Actor(), "upload.report_read", u.ID().String(), nil); err != nil {
						return err
					}
				}
				r := UploadReport{ID: u.ID().String(), OriginalName: u.OriginalName, Scrub: u.Scrub}
				if rep, ok := u.Report(); ok {
					r.Report = &rep
				}
				out = &uploadReportOut{Body: r}
				return nil
			})
			return out, err
		})
}
