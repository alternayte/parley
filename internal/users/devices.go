package users

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/ids"
)

// Device kinds (§13.2).
const (
	DeviceAPNs    = "apns"
	DeviceFCM     = "fcm"
	DeviceWebPush = "webpush"

	// MaxDevices is the most devices per user that the app limit devices_per_user may allow (Appendix B.1).
	MaxDevices = 25
)

// Errors of devices.
var (
	ErrDeviceNotFound = errors.New("device not found")
	ErrTooManyDevices = errors.New("the user has the most devices that the app allows: remove one first")
)

// Device is a push target of a user. Token is the APNs or FCM token, or the JSON of a Web Push subscription.
type Device struct {
	ID           uuid.UUID
	UserID       ids.UserID
	Kind         string
	Token        string
	Last4        string
	ProviderName string
	CreatedAt    time.Time
}

func deviceAAD(appID uuid.UUID, kind, hash string) []byte {
	return []byte("parley:device:" + appID.String() + ":" + kind + ":" + hash)
}

// tokenHash is a keyed hash of a token: it finds a token again without storing it in plain text.
func tokenHash(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, kind, token string) (string, error) {
	key, err := keys.Derive(ctx, appID, "device_token")
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(kind + "\x00" + token))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// RegisterDevice stores a device of a user. A token that another user of the app registered moves to this user:
// one device has one signed-in user. A user has at most the app limit devices_per_user devices.
func RegisterDevice(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, user ids.UserID, kind, token, provider string) (*Device, error) {
	switch kind {
	case DeviceAPNs, DeviceFCM, DeviceWebPush:
	default:
		return nil, invalid("kind must be apns, fcm or webpush")
	}
	if token == "" || len(token) > 4096 {
		return nil, invalid("the token needs 1 to 4,096 characters")
	}
	hash, err := tokenHash(ctx, keys, appID, kind, token)
	if err != nil {
		return nil, err
	}
	tx := drel.MustFromContext(ctx)
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM devices WHERE app_id = $1 AND user_id = $2 AND NOT (kind = $3 AND token_hash = $4)`,
		appID, string(user), kind, hash).Scan(&n); err != nil {
		return nil, fmt.Errorf("count devices: %w", err)
	}
	app, err := apps.Get(ctx, appID)
	if err != nil {
		return nil, err
	}
	limit := app.Settings.Limits.DevicesPerUser
	if limit < 1 || limit > MaxDevices {
		limit = MaxDevices
	}
	if n >= limit {
		return nil, ErrTooManyDevices
	}
	sealed, err := keys.Seal(ctx, appID, []byte(token), deviceAAD(appID, kind, hash))
	if err != nil {
		return nil, err
	}
	last4 := token
	if len(last4) > 4 {
		last4 = last4[len(last4)-4:]
	}
	d := &Device{UserID: user, Kind: kind, Token: token, Last4: last4, ProviderName: provider}
	err = tx.QueryRow(ctx, `
		INSERT INTO devices (app_id, id, user_id, kind, token_hash, ciphertext, nonce, key_version, last4, provider_name)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (app_id, kind, token_hash) DO UPDATE SET user_id = $3, provider_name = $10
		RETURNING id, created_at`,
		appID, uuid.New(), string(user), kind, hash, sealed.Ciphertext, sealed.Nonce, sealed.KeyVersion, last4, provider).Scan(&d.ID, &d.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("store device: %w", err)
	}
	return d, nil
}

// Devices returns the devices of a user, with their tokens decrypted.
func Devices(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, user ids.UserID) ([]Device, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT id, kind, token_hash, ciphertext, nonce, key_version, last4,
		provider_name, created_at FROM devices WHERE app_id = $1 AND user_id = $2 ORDER BY created_at, id`, appID, string(user))
	if err != nil {
		return nil, fmt.Errorf("load devices: %w", err)
	}
	type stored struct {
		d    Device
		hash string
		s    apps.Sealed
	}
	var list []stored
	for rows.Next() {
		var r stored
		if err := rows.Scan(&r.d.ID, &r.d.Kind, &r.hash, &r.s.Ciphertext, &r.s.Nonce, &r.s.KeyVersion, &r.d.Last4, &r.d.ProviderName,
			&r.d.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		r.d.UserID = user
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Device, 0, len(list))
	for _, r := range list {
		tok, err := keys.Open(ctx, appID, r.s, deviceAAD(appID, r.d.Kind, r.hash))
		if err != nil {
			return nil, fmt.Errorf("open device token: %w", err)
		}
		r.d.Token = string(tok)
		out = append(out, r.d)
	}
	return out, nil
}

// RemoveDevice deletes one device of a user.
func RemoveDevice(ctx context.Context, appID uuid.UUID, user ids.UserID, id uuid.UUID) error {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM devices WHERE app_id = $1 AND user_id = $2 AND id = $3`,
		appID, string(user), id)
	if err != nil {
		return fmt.Errorf("remove device: %w", err)
	}
	if n == 0 {
		return ErrDeviceNotFound
	}
	return nil
}

// DropDevice deletes a device that a push provider reported as invalid (§13.2).
func DropDevice(ctx context.Context, appID, id uuid.UUID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM devices WHERE app_id = $1 AND id = $2`, appID, id); err != nil {
		return fmt.Errorf("drop device: %w", err)
	}
	return nil
}

// HaveDevices returns the users among list who have at least one device.
func HaveDevices(ctx context.Context, appID uuid.UUID, list []ids.UserID) (map[ids.UserID]bool, error) {
	out := map[ids.UserID]bool{}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT DISTINCT user_id FROM devices WHERE app_id = $1 AND user_id = ANY($2)`,
		appID, rawIDs(list))
	if err != nil {
		return nil, fmt.Errorf("load devices: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out[ids.UserID(u)] = true
	}
	return out, rows.Err()
}
