package apps

import (
	"context"
	"errors"
	"fmt"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Errors of Idempotency-Key (§12.5).
var (
	ErrIdempotencyReuse   = errors.New("the Idempotency-Key was used with another request")
	ErrIdempotencyRunning = errors.New("a request with this Idempotency-Key is still running")
)

// Stored is the answer that a repeat of an idempotent request gets.
type Stored struct {
	Status      int
	ContentType string
	Body        []byte
}

// ClaimIdempotency starts a request with a key. It returns the stored answer of an earlier request with the same
// key and hash, or nil when this request is the first and must run. It runs in the app transaction of ctx.
func ClaimIdempotency(ctx context.Context, appID uuid.UUID, key, route, hash string) (*Stored, error) {
	tx := drel.MustFromContext(ctx)
	n, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (app_id, key, route, request_hash) VALUES ($1, $2, $3, $4)
		ON CONFLICT (app_id, key) DO NOTHING`, appID, key, route, hash)
	if err != nil {
		return nil, fmt.Errorf("claim idempotency key: %w", err)
	}
	if n == 1 {
		return nil, nil
	}
	var gotHash string
	var status *int
	var ct *string
	var body []byte
	err = tx.QueryRow(ctx, `SELECT request_hash, status, content_type, response FROM idempotency_keys
		WHERE app_id = $1 AND key = $2 AND created_at > now() - interval '24 hours'`, appID, key).Scan(&gotHash, &status, &ct, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		// An expired row that the cleanup job has not removed yet: this request starts over.
		if _, err := tx.Exec(ctx, `UPDATE idempotency_keys SET route = $3, request_hash = $4, status = NULL, content_type = NULL,
			response = NULL, created_at = now() WHERE app_id = $1 AND key = $2`, appID, key, route, hash); err != nil {
			return nil, fmt.Errorf("claim idempotency key: %w", err)
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load idempotency key: %w", err)
	}
	if gotHash != hash {
		return nil, ErrIdempotencyReuse
	}
	if status == nil {
		return nil, ErrIdempotencyRunning
	}
	return &Stored{Status: *status, ContentType: *ct, Body: body}, nil
}

// StoreIdempotency saves the answer of a request that claimed a key.
func StoreIdempotency(ctx context.Context, appID uuid.UUID, key string, s Stored) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE idempotency_keys SET status = $3, content_type = $4, response = $5
		WHERE app_id = $1 AND key = $2`, appID, key, s.Status, s.ContentType, s.Body); err != nil {
		return fmt.Errorf("store idempotency answer: %w", err)
	}
	return nil
}

// ReleaseIdempotency removes a claim whose request failed on the server side, so a retry runs again.
func ReleaseIdempotency(ctx context.Context, appID uuid.UUID, key string) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM idempotency_keys WHERE app_id = $1 AND key = $2`, appID, key); err != nil {
		return fmt.Errorf("release idempotency key: %w", err)
	}
	return nil
}

// PurgeIdempotency deletes keys older than 24 hours (§16 retention).
func PurgeIdempotency(ctx context.Context, appID uuid.UUID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM idempotency_keys WHERE app_id = $1 AND created_at < now() - interval '24 hours'`,
		appID); err != nil {
		return fmt.Errorf("purge idempotency keys: %w", err)
	}
	return nil
}
