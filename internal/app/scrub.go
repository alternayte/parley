package app

import (
	"context"
	"errors"
	"os"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/files"
)

// scrubUpload cleans an upload before it becomes attachable (§11.1, D-15). The row is pending while the scrub runs:
// a member gets 409 on attach and download. A file that cannot be cleaned is refused with the reason, and its row
// and object are removed.
func (s *Server) scrubUpload(ctx context.Context, c *Caller, fin files.SaveInput, id uuid.UUID, rec *files.Received, sc files.Scrubber) (*uploadOut, error) {
	app := c.App.ID()
	if err := s.DB.InApp(ctx, app, func(ctx context.Context) error {
		_, err := files.Insert(ctx, fin, id, rec, files.ScrubPending)
		return err
	}); err != nil {
		return nil, err
	}
	drop := func() {
		_ = s.DB.InApp(context.WithoutCancel(ctx), app, func(ctx context.Context) error { return files.DeleteRow(ctx, app, id) })
	}
	out, err := os.CreateTemp("", "parley-scrub-*")
	if err != nil {
		drop()
		return nil, err
	}
	out.Close()
	defer os.Remove(out.Name())
	report, err := sc.Scrub(ctx, rec.File.Name(), out.Name())
	if err != nil {
		drop()
		if errors.Is(err, files.ErrUnscrubbable) {
			return nil, NewProblem("scrub_refused", err.Error(), "")
		}
		return nil, err
	}
	clean, err := files.ReceiveFile(out.Name())
	if err != nil {
		drop()
		return nil, err
	}
	defer clean.Close()
	clean.MIME = rec.MIME
	if err := s.putObject(ctx, fin, id, clean); err != nil {
		drop()
		return nil, err
	}
	var u *files.Upload
	err = s.DB.InApp(ctx, app, func(ctx context.Context) error {
		var err error
		if u, err = files.MarkScrubbed(ctx, app, id, clean.Size, clean.SHA256, report, fin.Record); err != nil {
			return err
		}
		return files.OpenOne(ctx, s.Keys, app, u)
	})
	if err != nil {
		drop()
		_ = s.Store.Delete(context.WithoutCancel(ctx), files.ObjectKey(app, id))
		return nil, err
	}
	return &uploadOut{Body: uploadView(u)}, nil
}
