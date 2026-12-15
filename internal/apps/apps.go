// Package apps holds apps, their keys and secrets, data keys and versioned settings.
package apps

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/outbound"
)

// App statuses.
const (
	StatusActive    = "active"
	StatusSuspended = "suspended"
	StatusDeleted   = "deleted"
	StatusShredded  = "shredded" // a deleted app after the shred: rows, objects and keys are gone (§16)
)

// MaxActiveSecrets is the number of secrets that can verify tokens at one time (§6.1).
const MaxActiveSecrets = 2

// Errors of the apps feature.
var (
	ErrNotFound       = errors.New("app not found")
	ErrTooManySecrets = errors.New("an app has at most two active secrets: revoke one first")
	ErrLastSecret     = errors.New("an app needs one active secret: add a new secret before you revoke this one")
	ErrUnknownSetting = errors.New("unknown setting")
	ErrInvalidSetting = errors.New("invalid setting value")
	ErrInvalidName    = errors.New("an app name must have 1 to 100 characters")
)

// Service holds the dependencies of the apps feature.
type Service struct {
	DB   *db.DB
	Keys *Keyring
}

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func newAPIKey() string {
	b := make([]byte, 15)
	_, _ = rand.Read(b)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

func secretAAD(appID, secretID uuid.UUID) []byte {
	return []byte("parley:app_secret:" + appID.String() + ":" + secretID.String())
}

// Created is a new app with its first secret in plain text. The secret is shown once.
type Created struct {
	App    *App
	Secret string
}

// Create makes an app with an API key, a data key and one secret.
func (s *Service) Create(ctx context.Context, name, actor string) (*Created, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 100 {
		return nil, ErrInvalidName
	}
	var out Created
	id := uuid.New()
	err := s.DB.InApp(ctx, id, func(ctx context.Context) error {
		tx := drel.MustFromContext(ctx)
		a := &App{Name: name, APIKey: newAPIKey(), Status: StatusActive, Settings: DefaultSettings(), SettingsRevision: 1}
		a.SetID(id)
		drel.NewTxRepository(tx, AppMeta).Add(a)
		if err := tx.SaveChanges(ctx); err != nil {
			return fmt.Errorf("create app: %w", err)
		}
		if _, err := s.Keys.DataKey(ctx, id); err != nil {
			return err
		}
		secret, err := s.addSecret(ctx, id)
		if err != nil {
			return err
		}
		if err := recordChange(ctx, &id, "app", db.JSON{}, mustJSON(map[string]string{"name": name}), 1, actor); err != nil {
			return err
		}
		out = Created{App: a, Secret: secret}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func mustJSON(v any) db.JSON {
	b, _ := json.Marshal(v)
	return db.JSON{Raw: b}
}

// Get returns an app that is not deleted. apps is an instance table, so any transaction can read it.
func Get(ctx context.Context, id uuid.UUID) (*App, error) {
	a, err := drel.NewTxRepository(drel.MustFromContext(ctx), AppMeta).AsNoTracking().
		Where(drel.And(Apps.ID.Eq(id), Apps.Status.NotIn(StatusDeleted, StatusShredded))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load app: %w", err)
	}
	if a == nil {
		return nil, ErrNotFound
	}
	return a, nil
}

// ByAPIKey returns the app with a public API key.
func ByAPIKey(ctx context.Context, apiKey string) (*App, error) {
	a, err := drel.NewTxRepository(drel.MustFromContext(ctx), AppMeta).AsNoTracking().
		Where(drel.And(Apps.APIKey.Eq(apiKey), Apps.Status.NotIn(StatusDeleted, StatusShredded))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load app: %w", err)
	}
	if a == nil {
		return nil, ErrNotFound
	}
	return a, nil
}

// List returns every app that is not deleted, oldest first.
func List(ctx context.Context) ([]*App, error) {
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), AppMeta).AsNoTracking().
		Where(Apps.Status.NotIn(StatusDeleted, StatusShredded)).OrderBy(Apps.CreatedAt.Asc()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list apps: %w", err)
	}
	return list, nil
}

func loadTracked(ctx context.Context, id uuid.UUID) (*App, error) {
	a, err := drel.NewTxRepository(drel.MustFromContext(ctx), AppMeta).
		Where(drel.And(Apps.ID.Eq(id), Apps.Status.NotIn(StatusDeleted, StatusShredded))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load app: %w", err)
	}
	if a == nil {
		return nil, ErrNotFound
	}
	return a, nil
}

// Rename changes the name of an app.
func (s *Service) Rename(ctx context.Context, id uuid.UUID, name, actor string) (*App, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 100 {
		return nil, ErrInvalidName
	}
	var out *App
	err := s.DB.InApp(ctx, id, func(ctx context.Context) error {
		a, err := loadTracked(ctx, id)
		if err != nil {
			return err
		}
		if a.Name == name {
			out = a
			return nil
		}
		old := a.Name
		a.Name = name
		a.SettingsRevision++
		out = a
		return recordChange(ctx, &id, "name", mustJSON(old), mustJSON(name), a.SettingsRevision, actor)
	})
	return out, err
}

// SetStatus suspends, reactivates or deletes an app.
func (s *Service) SetStatus(ctx context.Context, id uuid.UUID, status, actor string) (*App, error) {
	if !slices.Contains([]string{StatusActive, StatusSuspended, StatusDeleted}, status) {
		return nil, fmt.Errorf("%w: status must be active, suspended or deleted", ErrInvalidSetting)
	}
	var out *App
	err := s.DB.InApp(ctx, id, func(ctx context.Context) error {
		a, err := loadTracked(ctx, id)
		if err != nil {
			return err
		}
		if a.Status == status {
			out = a
			return nil
		}
		old := a.Status
		a.Status = status
		if status == StatusDeleted {
			now := time.Now().UTC()
			a.DeletedAt = &now
		}
		a.SettingsRevision++
		out = a
		return recordChange(ctx, &id, "status", mustJSON(old), mustJSON(status), a.SettingsRevision, actor)
	})
	return out, err
}

// SecretInfo is what responses show of a secret (SI-07: only last4).
type SecretInfo struct {
	ID        uuid.UUID
	Last4     string
	CreatedAt time.Time
	RevokedAt *time.Time
}

func (s *Service) addSecret(ctx context.Context, appID uuid.UUID) (string, error) {
	tx := drel.MustFromContext(ctx)
	n, err := drel.NewTxRepository(tx, AppSecretMeta).Where(drel.And(AppSecrets.AppID.Eq(appID), AppSecrets.RevokedAt.IsNull())).Count(ctx)
	if err != nil {
		return "", fmt.Errorf("count secrets: %w", err)
	}
	if n >= MaxActiveSecrets {
		return "", ErrTooManySecrets
	}
	plain := randomToken(32)
	row := &AppSecret{AppID: appID, Last4: plain[len(plain)-4:]}
	drel.NewTxRepository(tx, AppSecretMeta).Add(row) // stamps the ID
	sealed, err := s.Keys.Seal(ctx, appID, []byte(plain), secretAAD(appID, row.ID()))
	if err != nil {
		return "", err
	}
	row.Ciphertext = b64.EncodeToString(sealed.Ciphertext)
	row.Nonce = b64.EncodeToString(sealed.Nonce)
	row.KeyVersion = sealed.KeyVersion
	return plain, nil
}

// AddSecret adds a second active secret for rotation and returns it in plain text once.
func (s *Service) AddSecret(ctx context.Context, appID uuid.UUID, actor string) (string, SecretInfo, error) {
	var plain string
	var info SecretInfo
	err := s.DB.InApp(ctx, appID, func(ctx context.Context) error {
		if _, err := Get(ctx, appID); err != nil {
			return err
		}
		p, err := s.addSecret(ctx, appID)
		if err != nil {
			return err
		}
		plain = p
		if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
			return err
		}
		list, err := secretRows(ctx, appID)
		if err != nil {
			return err
		}
		for _, r := range list {
			if r.Last4 == p[len(p)-4:] && r.RevokedAt == nil {
				info = SecretInfo{ID: r.ID(), Last4: r.Last4, CreatedAt: r.CreatedAt()}
			}
		}
		return recordChange(ctx, &appID, "secret.add", db.JSON{}, mustJSON(map[string]string{"last4": info.Last4}), 0, actor)
	})
	return plain, info, err
}

func secretRows(ctx context.Context, appID uuid.UUID) ([]*AppSecret, error) {
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), AppSecretMeta).AsNoTracking().
		Where(AppSecrets.AppID.Eq(appID)).OrderBy(AppSecrets.CreatedAt.Asc()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	return list, nil
}

// Secrets lists the secrets of an app without their values.
func Secrets(ctx context.Context, appID uuid.UUID) ([]SecretInfo, error) {
	list, err := secretRows(ctx, appID)
	if err != nil {
		return nil, err
	}
	out := make([]SecretInfo, 0, len(list))
	for _, r := range list {
		out = append(out, SecretInfo{ID: r.ID(), Last4: r.Last4, CreatedAt: r.CreatedAt(), RevokedAt: r.RevokedAt})
	}
	return out, nil
}

// RevokeSecret stops a secret from verifying tokens.
func (s *Service) RevokeSecret(ctx context.Context, appID, secretID uuid.UUID, actor string) error {
	return s.DB.InApp(ctx, appID, func(ctx context.Context) error {
		tx := drel.MustFromContext(ctx)
		rows, err := drel.NewTxRepository(tx, AppSecretMeta).
			Where(drel.And(AppSecrets.AppID.Eq(appID), AppSecrets.RevokedAt.IsNull())).All(ctx)
		if err != nil {
			return fmt.Errorf("list secrets: %w", err)
		}
		var target *AppSecret
		for _, r := range rows {
			if r.ID() == secretID {
				target = r
			}
		}
		if target == nil {
			return ErrNotFound
		}
		if len(rows) == 1 {
			return ErrLastSecret
		}
		now := time.Now().UTC()
		target.RevokedAt = &now
		return recordChange(ctx, &appID, "secret.revoke", mustJSON(map[string]string{"last4": target.Last4}), db.JSON{}, 0, actor)
	})
}

// ActiveSecrets returns the plain secrets that verify tokens. Run it in a transaction scoped to the app.
func (s *Service) ActiveSecrets(ctx context.Context, appID uuid.UUID) ([][]byte, error) {
	rows, err := drel.NewTxRepository(drel.MustFromContext(ctx), AppSecretMeta).AsNoTracking().
		Where(drel.And(AppSecrets.AppID.Eq(appID), AppSecrets.RevokedAt.IsNull())).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	out := make([][]byte, 0, len(rows))
	for _, r := range rows {
		ct, err1 := b64.DecodeString(r.Ciphertext)
		nonce, err2 := b64.DecodeString(r.Nonce)
		if err1 != nil || err2 != nil {
			return nil, errors.New("stored secret is not valid base64")
		}
		plain, err := s.Keys.Open(ctx, appID, Sealed{Ciphertext: ct, Nonce: nonce, KeyVersion: r.KeyVersion}, secretAAD(appID, r.ID()))
		if err != nil {
			return nil, fmt.Errorf("open app secret: %w", err)
		}
		out = append(out, plain)
	}
	return out, nil
}

// RevokeTokens makes every user token issued before now invalid for the app.
func (s *Service) RevokeTokens(ctx context.Context, appID uuid.UUID, actor string) error {
	return s.DB.InApp(ctx, appID, func(ctx context.Context) error {
		a, err := loadTracked(ctx, appID)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		a.TokensRevokedAt = &now
		return recordChange(ctx, &appID, "tokens_revoked_at", db.JSON{}, mustJSON(now), 0, actor)
	})
}

// UpdateSettings applies a partial settings change and records each changed key (REQ-CORE-007).
// patch keys are the JSON names of Settings fields.
func (s *Service) UpdateSettings(ctx context.Context, appID uuid.UUID, patch map[string]json.RawMessage, actor string) (*App, error) {
	var out *App
	err := s.DB.InApp(ctx, appID, func(ctx context.Context) error {
		a, err := loadTracked(ctx, appID)
		if err != nil {
			return err
		}
		cur := map[string]json.RawMessage{}
		b, _ := json.Marshal(a.Settings)
		_ = json.Unmarshal(b, &cur)
		type change struct {
			key      string
			old, new json.RawMessage
		}
		var changes []change
		for k, v := range patch {
			old, ok := cur[k]
			if !ok {
				return fmt.Errorf("%w: %s", ErrUnknownSetting, k)
			}
			if bytes.Equal(compact(old), compact(v)) {
				continue
			}
			changes = append(changes, change{k, old, v})
			cur[k] = v
		}
		if len(changes) == 0 {
			out = a
			return nil
		}
		nb, _ := json.Marshal(cur)
		var next Settings
		dec := json.NewDecoder(bytes.NewReader(nb))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&next); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidSetting, err)
		}
		if err := next.Validate(); err != nil {
			return err
		}
		a.Settings = next
		a.SettingsRevision++
		slices.SortFunc(changes, func(x, y change) int { return strings.Compare(x.key, y.key) })
		for _, c := range changes {
			if err := recordChange(ctx, &appID, c.key, db.JSON{Raw: c.old}, db.JSON{Raw: c.new}, a.SettingsRevision, actor); err != nil {
				return err
			}
		}
		out = a
		return nil
	})
	return out, err
}

func compact(b json.RawMessage) []byte {
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return b
	}
	return buf.Bytes()
}

// Validate checks the value rules of every setting.
func (st Settings) Validate() error {
	bad := func(msg string) error { return fmt.Errorf("%w: %s", ErrInvalidSetting, msg) }
	if st.MaxUserTokenTTLSec < 60 || st.MaxUserTokenTTLSec > 30*24*3600 {
		return bad("max_user_token_ttl_s must be between 60 and 2592000")
	}
	if !slices.Contains([]string{"hard_delete", "anonymize"}, st.OnUserDelete) {
		return bad("on_user_delete must be hard_delete or anonymize")
	}
	for _, m := range []string{st.PushMode, st.EmailMode} {
		if !slices.Contains([]string{"builtin", "delegate", "off"}, m) {
			return bad("push_mode and email_mode must be builtin, delegate or off")
		}
	}
	if !slices.Contains([]string{"any", "contacts", "off"}, st.ClientChannelCreation) {
		return bad("client_channel_creation must be any, contacts or off")
	}
	for _, o := range st.AllowedOrigins {
		if !validOrigin(o) {
			return bad("allowed_origins holds an origin that is not scheme://host[:port]: " + o)
		}
	}
	if j := st.JWKS; j.Enabled {
		if err := outbound.CheckURL(j.URL); err != nil {
			return bad("jwks.url: " + err.Error())
		}
		if j.Issuer == "" || j.Audience == "" {
			return bad("jwks mode needs jwks.issuer and jwks.audience")
		}
	}
	l := st.Limits
	if l.SocketsPerUser < 1 || l.FrameBytes < 1024 || l.FramesPerSecond < 1 || l.SendsPer10s < 1 ||
		l.ClientRequestsPer10s < 1 || l.ReactionsPer10s < 1 || l.UploadsPerMinute < 1 || l.ServerRequestsPerS < 1 {
		return bad("every limit must be a positive number")
	}
	if l.WebhooksPerApp < 0 || l.WebhooksPerApp > 10 || l.DevicesPerUser < 1 || l.DevicesPerUser > 25 {
		return bad("webhooks_per_app is at most 10 and devices_per_user is 1 to 25")
	}
	return nil
}

func validOrigin(o string) bool {
	scheme, rest, ok := strings.Cut(o, "://")
	if !ok || (scheme != "http" && scheme != "https") || rest == "" {
		return false
	}
	return !strings.ContainsAny(rest, "/?#*@ ")
}

// History returns the settings history of an app, newest first.
func History(ctx context.Context, appID uuid.UUID, limit int) ([]*SettingChange, error) {
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), SettingChangeMeta).AsNoTracking().
		Where(SettingChanges.AppID.Eq(&appID)).OrderBy(SettingChanges.CreatedAt.Desc()).Take(limit).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("settings history: %w", err)
	}
	return list, nil
}

func recordChange(ctx context.Context, appID *uuid.UUID, key string, old, new db.JSON, revision int, actor string) error {
	scope := "instance"
	if appID != nil {
		scope = "app"
	}
	if len(old.Raw) == 0 {
		old.Raw = json.RawMessage("null")
	}
	if len(new.Raw) == 0 {
		new.Raw = json.RawMessage("null")
	}
	drel.NewTxRepository(drel.MustFromContext(ctx), SettingChangeMeta).Add(&SettingChange{
		Scope: scope, AppID: appID, Key: key, Old: old, New: new, Revision: revision, ChangedBy: actor,
	})
	// Every app, key and setting change is also an audit row (REQ-CORE-008). Settings hold no secrets; a secret
	// change records only its last four characters.
	action, target := "setting.changed", "instance"
	if appID != nil {
		target = "app:" + appID.String()
	}
	switch key {
	case "app":
		action = "app.created"
	case "name":
		action = "app.renamed"
	case "status":
		action = "app.status_changed"
	case "secret.add":
		action = "key.secret_added"
	case "secret.revoke":
		action = "key.secret_revoked"
	case "tokens_revoked_at":
		action = "app.tokens_revoked"
	}
	return audit.Write(ctx, audit.Entry{AppID: appID, Actor: actor, Action: action, Target: target,
		Details: map[string]any{"key": key, "old": old.Raw, "new": new.Raw, "revision": revision}})
}

// MarkShredded records that the shred of a deleted app is done.
func MarkShredded(ctx context.Context, id uuid.UUID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE apps SET status = $2, updated_at = now() WHERE id = $1 AND status = $3`,
		id, StatusShredded, StatusDeleted); err != nil {
		return fmt.Errorf("mark app shredded: %w", err)
	}
	return nil
}

// StatusOf returns the status of an app, deleted and shredded apps included.
func StatusOf(ctx context.Context, id uuid.UUID) (string, error) {
	var status string
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT status FROM apps WHERE id = $1`, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load app status: %w", err)
	}
	return status, nil
}
