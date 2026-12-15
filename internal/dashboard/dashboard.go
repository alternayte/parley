// Package dashboard holds dashboard accounts (auth-all), their roles and the first-admin setup link.
package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"time"

	authall "github.com/alternayte/auth-all"
	"github.com/alternayte/auth-all/apierr"
	"github.com/alternayte/auth-all/email"
	"github.com/alternayte/auth-all/plugins/passkeys"
	"github.com/alternayte/auth-all/ratelimit"
	"github.com/alternayte/auth-all/ratelimit/storelimit"
	"github.com/alternayte/auth-all/schema"
	"github.com/alternayte/auth-all/store"
	"github.com/alternayte/auth-all/store/postgres"
	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/db"
)

// BasePath is where the auth-all routes are mounted.
const BasePath = "/auth"

// Dashboard roles (§6.4).
const (
	RoleInstanceAdmin = "instance_admin"
	RoleAppAdmin      = "app_admin"
	RoleAppAuditor    = "app_auditor"
	RoleAppModerator  = "app_moderator"
	RoleAppViewer     = "app_viewer"
)

// AppRoles lists the roles that apply to one app.
var AppRoles = []string{RoleAppAdmin, RoleAppAuditor, RoleAppModerator, RoleAppViewer}

// Errors of the dashboard feature.
var (
	ErrSetupTokenInvalid = errors.New("the setup link is not valid or was used")
	ErrInvalidRole       = errors.New("unknown dashboard role")
)

// Options configure the auth-all instance.
type Options struct {
	DSN       string // parley_app, or parley_owner for migrations
	PublicURL string
	Log       *slog.Logger
	MaxConns  int32
	Sender    email.Sender // nil: no email; the CLI captures reset links with one
}

// Accounts wraps auth-all and its pool.
type Accounts struct {
	Auth *authall.Auth
	pool *pgxpool.Pool
}

// Close closes the pool.
func (a *Accounts) Close() { a.pool.Close() }

// Open builds auth-all on its own small pool (D-12).
func Open(ctx context.Context, o Options) (*Accounts, error) {
	cfg, err := pgxpool.ParseConfig(o.DSN)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if o.MaxConns == 0 {
		o.MaxConns = 4
	}
	cfg.MaxConns = o.MaxConns
	cfg.ConnConfig.RuntimeParams["search_path"] = db.Schema
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open auth pool: %w", err)
	}
	store, err := postgres.NewPool(pool)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("auth store: %w", err)
	}
	limiter, err := storelimit.New(store, ratelimit.DefaultSignInRules())
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("auth rate limiter: %w", err)
	}
	u, err := url.Parse(o.PublicURL)
	if err != nil || u.Host == "" {
		pool.Close()
		return nil, fmt.Errorf("PARLEY_PUBLIC_URL is not a URL: %q", o.PublicURL)
	}
	secure := u.Scheme == "https"
	opts := []authall.Option{
		authall.WithStore(store),
		authall.WithSchema(schema.Options{Prefix: "auth_", IDType: schema.IDUUID}),
		authall.WithSchemaCheck(authall.SchemaCheckCatalog),
		authall.WithBaseURL(o.PublicURL),
		authall.WithBasePath(BasePath),
		authall.WithEmailPassword(authall.EmailPasswordOptions{ResetPasswordURL: o.PublicURL + "/reset-password"}),
		authall.WithTOTP(authall.TOTPOptions{Issuer: "Parley"}),
		authall.WithStrictOriginCheck(),
		authall.WithCookie(authall.CookieOptions{Name: "parley.session", Secure: &secure}),
		authall.WithRateLimiter(limiter),
		authall.WithStrictRateLimiting(),
	}
	if net.ParseIP(u.Hostname()) == nil {
		// WebAuthn needs a domain name; an instance reached by IP address has password and TOTP only.
		opts = append(opts, authall.WithPlugins(passkeys.New(passkeys.RPID(u.Hostname()), passkeys.RPDisplayName("Parley"))))
	}
	if o.Log != nil {
		opts = append(opts, authall.WithLogger(o.Log))
	}
	if o.Sender != nil {
		opts = append(opts, authall.WithEmailSender(o.Sender))
	}
	a, err := authall.New(opts...)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("auth: %w", err)
	}
	return &Accounts{Auth: a, pool: pool}, nil
}

// MigrationFS returns auth-all's migrations for the enabled features, in drel's file format.
// The units always include the passkey tables, so a later change of PARLEY_PUBLIC_URL needs no migration.
func MigrationFS(ctx context.Context, o Options) (fs.FS, func(), error) {
	o.PublicURL = "http://localhost"
	acc, err := Open(ctx, o)
	if err != nil {
		return nil, nil, err
	}
	m, err := acc.Auth.Migrations(schema.Postgres)
	if err != nil {
		acc.Close()
		return nil, nil, fmt.Errorf("auth migrations: %w", err)
	}
	return m, acc.Close, nil
}

// GrantSQL gives parley_app the auth-all tables (run by `parley migrate` as the owner).
const GrantSQL = `DO $$
DECLARE t record;
BEGIN
  FOR t IN SELECT tablename FROM pg_tables WHERE schemaname = 'parley' AND tablename LIKE 'auth\_%' LOOP
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON parley.%I TO parley_app', t.tablename);
  END LOOP;
END $$`

// Grant gives an account a role (appID nil = instance role).
func Grant(ctx context.Context, d *db.DB, accountID uuid.UUID, appID *uuid.UUID, role, actor string) error {
	if appID == nil && role != RoleInstanceAdmin {
		return fmt.Errorf("%w: %s is an app role", ErrInvalidRole, role)
	}
	if appID != nil && !contains(AppRoles, role) {
		return fmt.Errorf("%w: %s", ErrInvalidRole, role)
	}
	run := func(ctx context.Context) error {
		_, err := drel.MustFromContext(ctx).Exec(ctx, `
			INSERT INTO dashboard_roles (app_id, account_id, role, created_by) VALUES ($1, $2, $3, $4)
			ON CONFLICT (coalesce(app_id, '00000000-0000-0000-0000-000000000000'::uuid), account_id)
			DO UPDATE SET role = EXCLUDED.role`, appID, accountID, role, actor)
		if err != nil {
			return err
		}
		return audit.Write(ctx, audit.Entry{AppID: appID, Actor: actor, Action: "dashboard_role.granted",
			Target: "account:" + accountID.String(), Details: map[string]any{"role": role}})
	}
	if appID == nil {
		return d.InInstance(ctx, run)
	}
	return d.InApp(ctx, *appID, run)
}

// Revoke removes the role of an account in an app (appID nil = instance role).
func Revoke(ctx context.Context, d *db.DB, accountID uuid.UUID, appID *uuid.UUID, actor string) error {
	run := func(ctx context.Context) error {
		n, err := drel.MustFromContext(ctx).Exec(ctx,
			`DELETE FROM dashboard_roles WHERE account_id = $1 AND app_id IS NOT DISTINCT FROM $2`, accountID, appID)
		if err != nil || n == 0 {
			return err
		}
		return audit.Write(ctx, audit.Entry{AppID: appID, Actor: actor, Action: "dashboard_role.revoked", Target: "account:" + accountID.String()})
	}
	if appID == nil {
		return d.InInstance(ctx, run)
	}
	return d.InApp(ctx, *appID, run)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// IsInstanceAdmin reports whether an account is an instance admin.
func IsInstanceAdmin(ctx context.Context, d *db.DB, accountID uuid.UUID) (bool, error) {
	var ok bool
	err := d.InInstance(ctx, func(ctx context.Context) error {
		return drel.MustFromContext(ctx).QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM dashboard_roles WHERE app_id IS NULL AND account_id = $1 AND role = 'instance_admin')`,
			accountID).Scan(&ok)
	})
	return ok, err
}

// AppRole returns the role of an account in an app, or "" when it has none. An instance admin is app_admin.
func AppRole(ctx context.Context, d *db.DB, accountID, appID uuid.UUID) (string, error) {
	admin, err := IsInstanceAdmin(ctx, d, accountID)
	if err != nil || admin {
		if admin {
			return RoleAppAdmin, nil
		}
		return "", err
	}
	var role string
	err = d.InApp(ctx, appID, func(ctx context.Context) error {
		err := drel.MustFromContext(ctx).QueryRow(ctx,
			`SELECT role FROM dashboard_roles WHERE app_id = $1 AND account_id = $2`, appID, accountID).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return role, err
}

// CreateAccount makes a dashboard account with email and password (the CLI path).
func (a *Accounts) CreateAccount(ctx context.Context, email, password string) (uuid.UUID, error) {
	u, err := a.Auth.CreateUser(ctx, authall.CreateUserInput{Email: email, Password: password, EmailVerified: true})
	if err != nil {
		if errors.Is(err, apierr.ErrEmailAlreadyExists) {
			existing, gerr := a.Auth.GetUserByEmail(ctx, email)
			if gerr != nil {
				return uuid.Nil, gerr
			}
			return uuid.Parse(existing.ID)
		}
		return uuid.Nil, fmt.Errorf("create account: %w", err)
	}
	return uuid.Parse(u.ID)
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// NeedsBootstrap reports whether no instance admin exists yet.
func NeedsBootstrap(ctx context.Context, d *db.DB) (bool, error) {
	var exists bool
	err := d.InInstance(ctx, func(ctx context.Context) error {
		return drel.MustFromContext(ctx).QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM dashboard_roles WHERE app_id IS NULL AND role = 'instance_admin')`).Scan(&exists)
	})
	return !exists, err
}

// IssueSetupLink stores a one-time token for the first admin and returns the link (valid 24 hours).
func IssueSetupLink(ctx context.Context, d *db.DB, publicURL, email string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	err := d.InInstance(ctx, func(ctx context.Context) error {
		tx := drel.MustFromContext(ctx)
		if _, err := tx.Exec(ctx, `UPDATE dashboard_setup_tokens SET used_at = now() WHERE used_at IS NULL`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO dashboard_setup_tokens (token_hash, email, expires_at) VALUES ($1, $2, $3)`,
			hashToken(token), strings.ToLower(strings.TrimSpace(email)), time.Now().Add(24*time.Hour))
		return err
	})
	if err != nil {
		return "", fmt.Errorf("store setup token: %w", err)
	}
	return publicURL + "/setup?token=" + token, nil
}

// RedeemSetupLink creates the first instance admin with a password and returns the account ID.
func (a *Accounts) RedeemSetupLink(ctx context.Context, d *db.DB, token, password string) (uuid.UUID, error) {
	var email string
	err := d.InInstance(ctx, func(ctx context.Context) error {
		err := drel.MustFromContext(ctx).QueryRow(ctx, `
			UPDATE dashboard_setup_tokens SET used_at = now()
			WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now() RETURNING email`, hashToken(token)).Scan(&email)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSetupTokenInvalid
		}
		return err
	})
	if err != nil {
		return uuid.Nil, err
	}
	id, err := a.CreateAccount(ctx, email, password)
	if err != nil {
		return uuid.Nil, err
	}
	if err := Grant(ctx, d, id, nil, RoleInstanceAdmin, "setup-link"); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// ResetLink runs auth-all's password reset flow in-process and returns the reset link instead of an email.
// It needs Accounts opened with a capturing Sender (see NewLinkCapture).
func (a *Accounts) ResetLink(ctx context.Context, capture *LinkCapture, publicURL, address string) (string, error) {
	if _, err := a.Auth.GetUserByEmail(ctx, address); err != nil {
		return "", fmt.Errorf("no account with email %s", address)
	}
	body := strings.NewReader(`{"email":` + strconv.Quote(address) + `}`)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, BasePath+"/password/forgot", body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", publicURL)
	rec := httptest.NewRecorder()
	a.Auth.Handler().ServeHTTP(rec, req)
	if rec.Code >= 300 {
		return "", fmt.Errorf("password reset failed with status %d: %s", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	select {
	case u := <-capture.links:
		return u, nil
	case <-time.After(5 * time.Second):
		return "", errors.New("the reset flow made no link")
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// LinkCapture is an email sender that keeps reset links instead of sending them.
type LinkCapture struct{ links chan string }

// NewLinkCapture returns a sender for Options.Sender.
func NewLinkCapture() *LinkCapture { return &LinkCapture{links: make(chan string, 1)} }

// Send keeps the link of a reset message.
func (c *LinkCapture) Send(_ context.Context, m email.Message) error {
	if m.Intent != email.IntentResetPassword {
		return nil
	}
	select {
	case c.links <- m.URL:
	default:
	}
	return nil
}

// TOTPEnabled reports whether an account has a confirmed second factor.
func (a *Accounts) TOTPEnabled(ctx context.Context, accountID uuid.UUID) (bool, error) {
	t, err := a.Auth.Store().TOTP().Get(ctx, accountID.String())
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return t.ConfirmedAt != nil, nil
}
