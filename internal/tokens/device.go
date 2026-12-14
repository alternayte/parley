package tokens

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Device authorization rules (RFC 8628).
const (
	DeviceTTL      = 10 * time.Minute
	DeviceInterval = 5 * time.Second
)

// Device poll answers that are not a token (RFC 8628 §3.5).
var (
	ErrPending  = errors.New("the login is waiting for approval in the dashboard")
	ErrSlowDown = errors.New("the CLI polls too fast")
	ErrExpired  = errors.New("the login request expired")
	ErrDenied   = errors.New("the login request was denied")
)

// userCodeAlphabet has no vowels and no look-alike characters.
const userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"

// DeviceRequest is a pending login.
type DeviceRequest struct {
	UserCode   string
	ClientName string
	Status     string
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

func userCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 0, 9)
	for i, v := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, userCodeAlphabet[int(v)%len(userCodeAlphabet)])
	}
	return string(out), nil
}

// NormalizeUserCode accepts a user code in any case, with or without the dash.
func NormalizeUserCode(s string) string {
	s = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "-", ""))
	if len(s) != 8 {
		return s
	}
	return s[:4] + "-" + s[4:]
}

// StartDevice makes a login request and returns the device code (for the CLI) and the user code (for the person).
func StartDevice(ctx context.Context, clientName string, now time.Time) (deviceCode, user string, err error) {
	clientName = strings.TrimSpace(clientName)
	if clientName == "" {
		clientName = "parley CLI"
	}
	if len(clientName) > 64 {
		clientName = clientName[:64]
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	deviceCode = base64.RawURLEncoding.EncodeToString(raw)
	if user, err = userCode(); err != nil {
		return "", "", err
	}
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM device_codes WHERE expires_at < $1`, now.Add(-time.Hour)); err != nil {
		return "", "", fmt.Errorf("clean device codes: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO device_codes (device_hash, user_code, client_name, expires_at) VALUES ($1, $2, $3, $4)`,
		Hash(deviceCode), user, clientName, now.Add(DeviceTTL)); err != nil {
		return "", "", fmt.Errorf("store device code: %w", err)
	}
	return deviceCode, user, nil
}

// GetDevice returns a login request by user code.
func GetDevice(ctx context.Context, user string) (*DeviceRequest, error) {
	d := &DeviceRequest{}
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT user_code, client_name, status, created_at, expires_at FROM device_codes
		WHERE user_code = $1`, NormalizeUserCode(user)).Scan(&d.UserCode, &d.ClientName, &d.Status, &d.CreatedAt, &d.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read device code: %w", err)
	}
	return d, nil
}

// DecideDevice approves (with an app and scopes) or denies a pending login request.
func DecideDevice(ctx context.Context, user string, approve bool, appID *uuid.UUID, scopes []string, actor string, now time.Time) error {
	status := "denied"
	if approve {
		status = "approved"
		if len(scopes) == 0 {
			return invalid("give at least one scope")
		}
		for _, s := range scopes {
			if !slices.Contains(AllScopes, s) {
				return invalid("scope %q is not read, write, admin, records or audit", s)
			}
		}
	}
	n, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE device_codes SET status = $2, app_id = $3, scopes = $4, approved_by = $5
		WHERE user_code = $1 AND status = 'pending' AND expires_at > $6`, NormalizeUserCode(user), status, appID, scopes, actor, now)
	if err != nil {
		return fmt.Errorf("decide device code: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Approval is an approved login request, used once: the caller makes the token in the app's transaction scope.
type Approval struct {
	AppID      *uuid.UUID
	Scopes     []string
	ApprovedBy string
	ClientName string
}

// Input is the token that an approval makes.
func (a *Approval) Input() Input {
	return Input{AppID: a.AppID, Name: "cli: " + a.ClientName, Kind: "person", Scopes: a.Scopes}
}

// PollDevice answers the CLI. After approval it marks the request used and returns the approval once.
func PollDevice(ctx context.Context, deviceCode string, now time.Time) (*Approval, error) {
	tx := drel.MustFromContext(ctx)
	var status, client string
	var approvedBy *string
	var appID *uuid.UUID
	var scopes []string
	var expires time.Time
	var last *time.Time
	err := tx.QueryRow(ctx, `SELECT status, client_name, approved_by, app_id, scopes, expires_at, last_poll_at FROM device_codes
		WHERE device_hash = $1 FOR UPDATE`, Hash(deviceCode)).Scan(&status, &client, &approvedBy, &appID, &scopes, &expires, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrExpired
	}
	if err != nil {
		return nil, fmt.Errorf("read device code: %w", err)
	}
	if !now.Before(expires) {
		return nil, ErrExpired
	}
	if _, err := tx.Exec(ctx, `UPDATE device_codes SET last_poll_at = $2 WHERE device_hash = $1`, Hash(deviceCode), now); err != nil {
		return nil, fmt.Errorf("mark device poll: %w", err)
	}
	if last != nil && now.Sub(*last) < DeviceInterval-time.Second {
		return nil, ErrSlowDown
	}
	switch status {
	case "pending":
		return nil, ErrPending
	case "denied":
		return nil, ErrDenied
	case "used":
		return nil, ErrExpired
	}
	if _, err := tx.Exec(ctx, `UPDATE device_codes SET status = 'used' WHERE device_hash = $1`, Hash(deviceCode)); err != nil {
		return nil, fmt.Errorf("use device code: %w", err)
	}
	return &Approval{AppID: appID, Scopes: scopes, ApprovedBy: *approvedBy, ClientName: client}, nil
}
