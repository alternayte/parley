package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/files"
)

type mediaIn struct {
	SignedID string `path:"signed_id" maxLength:"200" doc:"The signed media ID from a preview's image_url"`
}

type mediaOut struct {
	ContentType      string `header:"Content-Type"`
	CacheControl     string `header:"Cache-Control"`
	XContentTypeOpts string `header:"X-Content-Type-Options"`
	CSP              string `header:"Content-Security-Policy"`
	Body             []byte
}

// mediaRoutes serves the media proxy (§11.3): preview images of policy channels that Parley fetched and cleaned.
// The signed ID is the credential, so an <img> tag loads it without a token.
func (s *Server) mediaRoutes(api huma.API) {
	handlePublic(s, api, huma.Operation{OperationID: "getMedia", Method: http.MethodGet, Path: "/v1/media/{signed_id}",
		Tags: []string{"Files"}, Summary: "Get a preview image that Parley fetched and cleaned",
		Description: "In a policy channel, a preview's image_url points here. The viewer's browser never loads the third-party URL.",
		Responses: map[string]*huma.Response{"200": {Description: "The image", Content: map[string]*huma.MediaType{
			"image/*": {Schema: &huma.Schema{Type: "string", Format: "binary"}}}}}},
		func(ctx context.Context, in *mediaIn) (*mediaOut, error) {
			appID, sha, err := files.ParseMediaID(ctx, s.Keys, in.SignedID)
			if err != nil {
				return nil, NewProblem("not_found", "no such media", "")
			}
			rc, err := s.Store.Get(ctx, files.MediaKey(appID, sha))
			if errors.Is(err, files.ErrNoObject) {
				return nil, NewProblem("not_found", "no such media", "")
			}
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			b, err := io.ReadAll(io.LimitReader(rc, files.MediaMaxSize+1))
			if err != nil {
				return nil, err
			}
			t := http.DetectContentType(b)
			if !slices.Contains(files.ImageTypes, t) && !bytes.HasPrefix(b, []byte("II*\x00")) && !bytes.HasPrefix(b, []byte("MM\x00*")) {
				return nil, NewProblem("not_found", "no such media", "")
			}
			return &mediaOut{ContentType: t, CacheControl: "private, max-age=86400, immutable", XContentTypeOpts: "nosniff",
				CSP: "default-src 'none'", Body: b}, nil
		})
}
