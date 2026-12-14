// Package tokens holds the access tokens of the management API (§15.5, SI-22): instance or app scope, scopes, kind,
// expiry and revocation. A token secret is shown once; only its SHA-256 hash is stored.
package tokens

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/audit"
)

// Prefix starts every token secret.
const Prefix = "pk_"

// Scopes of a token.
const (
	ScopeRead    = "read"
	ScopeWrite   = "write"
	ScopeAdmin   = "admin"   // keys, members, settings, tokens
	ScopeRecords = "records" // record content, exports, legal holds, erasure
	ScopeAudit   = "audit"
)

// AllScopes lists the scopes in order.
var AllScopes = []string{ScopeRead, ScopeWrite, ScopeAdmin, ScopeRecords, ScopeAudit}

// Kinds of a token.
var Kinds = []string{"person", "agent", "ci"}

// Expiry rules.
const (
	DefaultTTL = 90 * 24 * time.Hour
	MaxTTL     = 365 * 24 * time.Hour
)

// Errors.
var (
	ErrInvalid  = errors.New("invalid access token request")
	ErrNotFound = errors.New("access token not found")
	ErrRefused  = errors.New("access token refused")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Has reports whether the token carries a scope. admin includes write, and write includes read.
func (t *Token) Has(scope string) bool {
	switch scope {
	case ScopeRead:
		return slices.ContainsFunc(t.Scopes, func(s string) bool { return s == ScopeRead || s == ScopeWrite || s == ScopeAdmin })
	case ScopeWrite:
		return slices.Contains(t.Scopes, ScopeWrite) || slices.Contains(t.Scopes, ScopeAdmin)
	}
	return slices.Contains(t.Scopes, scope)
}

// Input creates a token.
type Input struct {
	AppID  *uuid.UUID
	Name   string
	Kind   string
	Scopes []string
	TTL    time.Duration // 0: DefaultTTL
}

// Hash returns the stored form of a token secret.
func Hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Create makes a token in the instance transaction of ctx and returns it with its secret, which is never stored.
func Create(ctx context.Context, in Input, actor string, now time.Time) (*Token, string, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 64 {
		return nil, "", invalid("name must have 1 to 64 characters")
	}
	if in.Kind == "" {
		in.Kind = "person"
	}
	if !slices.Contains(Kinds, in.Kind) {
		return nil, "", invalid("kind must be person, agent or ci")
	}
	if len(in.Scopes) == 0 {
		return nil, "", invalid("give at least one scope: read, write, admin, records or audit")
	}
	scopes := []string{}
	for _, s := range in.Scopes {
		if !slices.Contains(AllScopes, s) {
			return nil, "", invalid("scope %q is not read, write, admin, records or audit", s)
		}
		if !slices.Contains(scopes, s) {
			scopes = append(scopes, s)
		}
	}
	ttl := in.TTL
	if ttl == 0 {
		ttl = DefaultTTL
	}
	if ttl < time.Hour || ttl > MaxTTL {
		return nil, "", invalid("the expiry must be between 1 hour and 365 days")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", fmt.Errorf("token secret: %w", err)
	}
	secret := Prefix + base64.RawURLEncoding.EncodeToString(raw)
	t := &Token{AppID: in.AppID, Name: in.Name, Kind: in.Kind, Scopes: scopes, Hash: Hash(secret), Prefix: secret[:7],
		CreatedBy: actor, ExpiresAt: now.Add(ttl).UTC()}
	drel.NewTxRepository(drel.MustFromContext(ctx), TokenMeta).Add(t)
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		return nil, "", fmt.Errorf("create access token: %w", err)
	}
	if err := audit.Write(ctx, audit.Entry{AppID: in.AppID, Actor: actor, Action: "token.create", Target: "token:" + t.ID().String(),
		Details: map[string]any{"name": t.Name, "kind": t.Kind, "scopes": t.Scopes, "expires_at": t.ExpiresAt}}); err != nil {
		return nil, "", err
	}
	return t, secret, nil
}

// Lookup finds a live token by its secret in the instance transaction of ctx, and marks its use at most once a
// minute.
func Lookup(ctx context.Context, secret string, now time.Time) (*Token, error) {
	if !strings.HasPrefix(secret, Prefix) {
		return nil, ErrRefused
	}
	h := Hash(secret)
	t, err := drel.NewTxRepository(drel.MustFromContext(ctx), TokenMeta).AsNoTracking().Where(Tokens.Hash.Eq(h)).First(ctx)
	if errors.Is(err, drel.ErrNotFound) {
		return nil, fmt.Errorf("%w: unknown token", ErrRefused)
	}
	if err != nil {
		return nil, fmt.Errorf("look up access token: %w", err)
	}
	if t.RevokedAt != nil {
		return nil, fmt.Errorf("%w: the token was revoked", ErrRefused)
	}
	if !now.Before(t.ExpiresAt) {
		return nil, fmt.Errorf("%w: the token expired", ErrRefused)
	}
	if t.LastUsedAt == nil || now.Sub(*t.LastUsedAt) > time.Minute {
		if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE access_tokens SET last_used_at = $2 WHERE id = $1`, t.ID(), now); err != nil {
			return nil, fmt.Errorf("mark access token use: %w", err)
		}
	}
	return t, nil
}

// Get returns a token by ID.
func Get(ctx context.Context, id uuid.UUID) (*Token, error) {
	t, err := drel.NewTxRepository(drel.MustFromContext(ctx), TokenMeta).Find(ctx, id)
	if errors.Is(err, drel.ErrNotFound) {
		return nil, ErrNotFound
	}
	return t, err
}

// List returns every token when all is true, else the tokens of the given apps, newest first.
func List(ctx context.Context, appIDs []uuid.UUID, all bool) ([]*Token, error) {
	q := drel.NewTxRepository(drel.MustFromContext(ctx), TokenMeta).AsNoTracking().OrderBy(Tokens.CreatedAt.Desc())
	list, err := q.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list access tokens: %w", err)
	}
	if all {
		return list, nil
	}
	out := []*Token{}
	for _, t := range list {
		if t.AppID != nil && slices.Contains(appIDs, *t.AppID) {
			out = append(out, t)
		}
	}
	return out, nil
}

// Revoke ends a token now.
func Revoke(ctx context.Context, t *Token, actor string, now time.Time) error {
	if t.RevokedAt != nil {
		return nil
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE access_tokens SET revoked_at = $2, updated_at = $2 WHERE id = $1`, t.ID(), now); err != nil {
		return fmt.Errorf("revoke access token: %w", err)
	}
	return audit.Write(ctx, audit.Entry{AppID: t.AppID, Actor: actor, Action: "token.revoke", Target: "token:" + t.ID().String(),
		Details: map[string]any{"name": t.Name}})
}
