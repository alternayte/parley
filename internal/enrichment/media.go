package enrichment

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/files"
)

// media fetches a preview image with the guard (images only, 2 MB), removes its metadata, stores it and returns
// its signed media ID (§11.3).
func (e *Enricher) media(ctx context.Context, appID uuid.UUID, target string) (string, error) {
	e.once.Do(func() { e.client = e.Guard.Client(FetchTimeout, MaxRedirects) })
	fctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(fctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "image/*")
	req.Header.Set("User-Agent", "Parley link preview")
	res, err := e.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", res.StatusCode)
	}
	rec, err := files.Receive(files.SaveInput{Body: res.Body, MaxSize: files.MediaMaxSize, Allowed: files.ImageTypes})
	if err != nil {
		return "", err
	}
	defer rec.Close()
	cancel()
	if !slices.Contains(files.ImageTypes, rec.MIME) {
		return "", fmt.Errorf("not an image: %s", rec.MIME)
	}
	out, err := os.CreateTemp("", "parley-media-*")
	if err != nil {
		return "", err
	}
	out.Close()
	defer os.Remove(out.Name())
	if _, err := (files.ImageScrubber{Tools: *e.Tools}).Scrub(ctx, rec.File.Name(), out.Name()); err != nil {
		return "", err
	}
	clean, err := files.ReceiveFile(out.Name())
	if err != nil {
		return "", err
	}
	defer clean.Close()
	if err := e.Store.Put(ctx, files.MediaKey(appID, clean.SHA256), clean.File, clean.Size, rec.MIME); err != nil {
		return "", err
	}
	return files.MediaID(ctx, e.Keys, appID, clean.SHA256)
}
