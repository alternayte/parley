package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"

	"github.com/alternayte/parley/internal/apps"
)

// maxIdempotentBody is the largest request body that Idempotency-Key covers.
const maxIdempotentBody = 1 << 20

// idempotency makes server POST routes honour Idempotency-Key (§12.5): a repeat with the same body gets the stored
// answer for 24 h; a repeat with another body gets 422.
func (s *Server) idempotency(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		c := CallerFrom(r.Context())
		if key == "" || r.Method != http.MethodPost || c == nil || c.App == nil || !c.AsServer() {
			next.ServeHTTP(w, r)
			return
		}
		if len(key) > 255 {
			writeJSONProblem(w, NewProblem("validation_failed", "Idempotency-Key is at most 255 characters", "Idempotency-Key"))
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxIdempotentBody+1))
		if err != nil {
			writeJSONProblem(w, NewProblem("validation_failed", "the body cannot be read", ""))
			return
		}
		if len(body) > maxIdempotentBody {
			writeJSONProblem(w, NewProblem("payload_too_large", "a request with Idempotency-Key has a body of at most 1 MB", ""))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h := sha256.New()
		h.Write([]byte(r.Method + " " + r.URL.RequestURI() + "\n"))
		h.Write(body)
		hash := hex.EncodeToString(h.Sum(nil))
		appID := c.App.ID()

		var stored *apps.Stored
		err = s.DB.InApp(r.Context(), appID, func(ctx context.Context) error {
			var err error
			stored, err = apps.ClaimIdempotency(ctx, appID, key, r.URL.Path, hash)
			return err
		})
		switch {
		case errors.Is(err, apps.ErrIdempotencyReuse):
			writeJSONProblem(w, NewProblem("idempotency_reuse", err.Error(), "Idempotency-Key"))
			return
		case errors.Is(err, apps.ErrIdempotencyRunning):
			writeJSONProblem(w, NewProblem("conflict", err.Error(), "Idempotency-Key"))
			return
		case err != nil:
			s.Log.Error("idempotency claim failed", "error", err)
			writeJSONProblem(w, NewProblem("internal", "the server failed", ""))
			return
		case stored != nil:
			w.Header().Set("Content-Type", stored.ContentType)
			w.Header().Set("Idempotent-Replayed", "true")
			w.WriteHeader(stored.Status)
			_, _ = w.Write(stored.Body)
			return
		}

		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		ctx := context.WithoutCancel(r.Context())
		err = s.DB.InApp(ctx, appID, func(ctx context.Context) error {
			if rec.status >= 500 {
				return apps.ReleaseIdempotency(ctx, appID, key)
			}
			return apps.StoreIdempotency(ctx, appID, key, apps.Stored{Status: rec.status, ContentType: w.Header().Get("Content-Type"), Body: rec.body.Bytes()})
		})
		if err != nil {
			s.Log.Error("idempotency store failed", "error", err)
		}
	})
}

// recorder passes a response through and keeps a copy.
type recorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *recorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.body.Write(b)
	return r.ResponseWriter.Write(b)
}
