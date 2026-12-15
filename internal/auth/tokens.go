// Package auth validates server and user tokens (§6.2) and authenticates requests.
package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/users"
)

// Errors of token validation. ErrUnauthenticated maps to 401, ErrForbidden to 403.
var (
	ErrUnauthenticated = errors.New("authentication failed")
	ErrForbidden       = errors.New("access is not allowed")
)

// Leeway allows small clock differences on iat and exp.
const Leeway = 60 * time.Second

// Claims are the checked claims of a token.
type Claims struct {
	UserID   ids.UserID
	Server   bool
	IssuedAt time.Time
	Expires  *time.Time
}

type tokenClaims struct {
	UserID string `json:"user_id"`
	Server bool   `json:"server"`
	jwt.RegisteredClaims
}

func fail(reason string) error { return fmt.Errorf("%w: %s", ErrUnauthenticated, reason) }

// VerifyHS256 checks a token signed with one of the app secrets. It does not check revocation.
func VerifyHS256(raw string, secrets [][]byte, s apps.Settings, now time.Time) (Claims, error) {
	if raw == "" {
		return Claims{}, fail("no token")
	}
	last := fail("no active secret")
	for _, secret := range secrets {
		var c tokenClaims
		_, err := jwt.ParseWithClaims(raw, &c, func(t *jwt.Token) (any, error) { return secret, nil },
			jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
			jwt.WithLeeway(Leeway), jwt.WithTimeFunc(func() time.Time { return now }))
		if err != nil {
			if errors.Is(err, jwt.ErrTokenSignatureInvalid) {
				last = fail("bad signature")
				continue
			}
			return Claims{}, fail(tokenReason(err))
		}
		return checkClaims(c, s, now)
	}
	return Claims{}, last
}

func tokenReason(err error) string {
	switch {
	case errors.Is(err, jwt.ErrTokenExpired):
		return "token expired"
	case errors.Is(err, jwt.ErrTokenNotValidYet), errors.Is(err, jwt.ErrTokenUsedBeforeIssued):
		return "token not valid yet"
	case errors.Is(err, jwt.ErrTokenSignatureInvalid), errors.Is(err, jwt.ErrTokenUnverifiable):
		return "bad signature or algorithm"
	default:
		return "malformed token"
	}
}

func checkClaims(c tokenClaims, s apps.Settings, now time.Time) (Claims, error) {
	out := Claims{Server: c.Server}
	if c.ExpiresAt != nil {
		e := c.ExpiresAt.Time
		out.Expires = &e
	}
	if c.IssuedAt != nil {
		out.IssuedAt = c.IssuedAt.Time
	}
	if c.Server {
		return out, nil
	}
	uid, err := ids.ParseUserID(c.UserID)
	if err != nil {
		return Claims{}, fail("user_id claim is missing")
	}
	out.UserID = uid
	if c.IssuedAt == nil {
		return Claims{}, fail("iat claim is missing")
	}
	if s.RequireTokenExpiry {
		if c.ExpiresAt == nil {
			return Claims{}, fail("exp claim is missing and the app requires it")
		}
		if c.ExpiresAt.Sub(c.IssuedAt.Time) > time.Duration(s.MaxUserTokenTTLSec)*time.Second {
			return Claims{}, fail("token lifetime is longer than the app allows")
		}
	}
	return out, nil
}

// Principal is the authenticated caller of a client or server route.
type Principal struct {
	App    *apps.App
	Server bool
	UserID ids.UserID // empty for a server token
	User   *users.User
	Claims Claims
}

// Authenticator checks API keys and tokens.
type Authenticator struct {
	DB   *db.DB
	Apps *apps.Service
	JWKS *JWKS
	Now  func() time.Time

	active activeCache
}

// activeCache remembers the users whose activity this node recorded in the current month, so that a user token
// writes user_activity about once per user per month per node. It forgets everything when the month changes or when
// it holds activeCacheMax users; a forgotten user costs one more insert that does nothing.
type activeCache struct {
	mu    sync.Mutex
	month string
	seen  map[string]struct{}
}

const activeCacheMax = 200_000

// add reports whether key is new in the month.
func (c *activeCache) add(month, key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.month != month || len(c.seen) >= activeCacheMax {
		c.month, c.seen = month, map[string]struct{}{}
	}
	if _, ok := c.seen[key]; ok {
		return false
	}
	c.seen[key] = struct{}{}
	return true
}

// forget removes key after a failed write, so the next request tries again.
func (c *activeCache) forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.seen, key)
}

func (a *Authenticator) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// Authenticate resolves the app from its public API key and checks the token (REST and sockets).
func (a *Authenticator) Authenticate(ctx context.Context, apiKey, token string) (*Principal, error) {
	if apiKey == "" {
		return nil, fail("Parley-Api-Key header is missing")
	}
	var p *Principal
	var appID uuid.UUID
	err := a.DB.InInstance(ctx, func(ctx context.Context) error {
		app, err := apps.ByAPIKey(ctx, apiKey)
		if err != nil {
			return fail("unknown API key")
		}
		appID = app.ID()
		p = &Principal{App: app}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = a.DB.InApp(ctx, appID, func(ctx context.Context) error {
		if p.App.Status != apps.StatusActive {
			return fmt.Errorf("%w: the app is suspended", ErrForbidden)
		}
		secrets, err := a.Apps.ActiveSecrets(ctx, appID)
		if err != nil {
			return err
		}
		c, err := a.verify(ctx, token, secrets, p.App.Settings)
		if err != nil {
			return err
		}
		p.Claims = c
		if c.Server {
			p.Server = true
			return nil
		}
		if rev := p.App.TokensRevokedAt; rev != nil && c.IssuedAt.Before(rev.Truncate(time.Second)) {
			return fail("token was revoked")
		}
		u, err := users.Get(ctx, appID, c.UserID)
		if errors.Is(err, users.ErrNotFound) {
			return fail("user does not exist")
		}
		if err != nil {
			return err
		}
		if rev := u.TokensRevokedBefore; rev != nil && c.IssuedAt.Before(*rev) {
			return fail("token was revoked")
		}
		if u.DeactivatedAt != nil {
			return fmt.Errorf("%w: %v", ErrForbidden, users.ErrDeactivated)
		}
		p.UserID = c.UserID
		p.User = u
		now := a.now().UTC()
		key := appID.String() + "/" + string(c.UserID)
		if a.active.add(now.Format("2006-01"), key) {
			if _, err := users.MarkActive(ctx, appID, c.UserID, now); err != nil {
				a.active.forget(key)
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// verify checks a token in the app's token mode. Server tokens are HS256 with an app secret in every mode (D-11). In
// JWKS mode a user token must come from the identity provider: an HS256 user token is refused.
func (a *Authenticator) verify(ctx context.Context, token string, secrets [][]byte, s apps.Settings) (Claims, error) {
	if !s.JWKS.Enabled {
		return VerifyHS256(token, secrets, s, a.now())
	}
	alg := ""
	if t, _, err := jwt.NewParser().ParseUnverified(token, jwt.MapClaims{}); err == nil {
		alg, _ = t.Header["alg"].(string)
	}
	if alg == jwt.SigningMethodHS256.Alg() {
		c, err := VerifyHS256(token, secrets, s, a.now())
		if err != nil {
			return Claims{}, err
		}
		if !c.Server {
			return Claims{}, fail("the app takes user tokens from its identity provider only (JWKS mode)")
		}
		return c, nil
	}
	if token == "" {
		return Claims{}, fail("no token")
	}
	return a.JWKS.VerifyJWKS(ctx, token, s, a.now())
}

// SignUserToken makes an HS256 user token (for `parley token user` and the server SDK helpers).
func SignUserToken(secret []byte, userID ids.UserID, ttl time.Duration, now time.Time) (string, error) {
	c := tokenClaims{UserID: string(userID), RegisteredClaims: jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(now)}}
	if ttl > 0 {
		c.ExpiresAt = jwt.NewNumericDate(now.Add(ttl))
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(secret)
}

// SignServerToken makes an HS256 server token.
func SignServerToken(secret []byte, now time.Time) (string, error) {
	c := tokenClaims{Server: true, RegisteredClaims: jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(now)}}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(secret)
}
