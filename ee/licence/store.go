//go:build ee

package licence

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alternayte/drel"
	"github.com/jackc/pgx/v5"
)

// Load returns the stored claims of the instance, or zero claims when no key is stored. It runs in an instance
// transaction.
func Load(ctx context.Context) (LicenceClaims, error) {
	var raw []byte
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT claims FROM licence`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return LicenceClaims{}, nil
	}
	if err != nil {
		return LicenceClaims{}, fmt.Errorf("load licence: %w", err)
	}
	var c LicenceClaims
	if err := json.Unmarshal(raw, &c); err != nil {
		return LicenceClaims{}, fmt.Errorf("decode licence: %w", err)
	}
	return c, nil
}

// Save verifies key with pub and stores it as the key of the instance.
func Save(ctx context.Context, key string, pub ed25519.PublicKey, now time.Time) (LicenceClaims, error) {
	c, err := Verify(key, pub)
	if err != nil {
		return LicenceClaims{}, err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return LicenceClaims{}, err
	}
	_, err = drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO licence (id, key, claims, verified_at) VALUES (true, $1, $2, $3)
		ON CONFLICT (id) DO UPDATE SET key = excluded.key, claims = excluded.claims, verified_at = excluded.verified_at`,
		key, raw, now)
	if err != nil {
		return LicenceClaims{}, fmt.Errorf("save licence: %w", err)
	}
	return c, nil
}
