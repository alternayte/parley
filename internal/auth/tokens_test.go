package auth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/testkit"
	"github.com/alternayte/parley/internal/users"
)

func ptr[T any](v T) *T { return &v }

func setup(t *testing.T) (*testkit.Env, testkit.App, *auth.Authenticator) {
	env := testkit.New(t)
	acme := env.CreateApp(t, "acme")
	env.InApp(t, acme, func(ctx context.Context) error {
		_, err := users.Upsert(ctx, acme.ID(), []users.Input{{ID: "u_cnry7f3a_ana", Name: ptr("Cnry7f3a Ana Quill")}})
		return err
	})
	return env, acme, &auth.Authenticator{DB: env.DB, Apps: env.Apps}
}

func sign(t *testing.T, secret []byte, claims jwt.MapClaims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSCN_APP_004_UserTokenRules(t *testing.T) {
	ctx := context.Background()
	env, acme, a := setup(t)
	now := time.Now()
	ana := "u_cnry7f3a_ana"

	cases := []struct {
		name   string
		token  string
		wantOK bool
	}{
		{"valid", sign(t, acme.Secret, jwt.MapClaims{"user_id": ana, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}), true},
		{"no exp", sign(t, acme.Secret, jwt.MapClaims{"user_id": ana, "iat": now.Unix()}), false},
		{"no iat", sign(t, acme.Secret, jwt.MapClaims{"user_id": ana, "exp": now.Add(time.Hour).Unix()}), false},
		{"expired", sign(t, acme.Secret, jwt.MapClaims{"user_id": ana, "iat": now.Add(-2 * time.Hour).Unix(), "exp": now.Add(-time.Hour).Unix()}), false},
		{"wrong secret", sign(t, []byte("not-the-secret"), jwt.MapClaims{"user_id": ana, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}), false},
		{"too long", sign(t, acme.Secret, jwt.MapClaims{"user_id": ana, "iat": now.Unix(), "exp": now.Add(31 * 24 * time.Hour).Unix()}), false},
	}
	none, _ := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{"user_id": ana, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}).
		SignedString(jwt.UnsafeAllowNoneSignatureType)
	cases = append(cases, struct {
		name   string
		token  string
		wantOK bool
	}{"alg none", none, false})

	for _, c := range cases {
		p, err := a.Authenticate(ctx, acme.APIKey, c.token)
		if c.wantOK && (err != nil || p.UserID != ids.UserID(ana)) {
			t.Errorf("%s: got %v, want accepted", c.name, err)
		}
		if !c.wantOK && !errors.Is(err, auth.ErrUnauthenticated) {
			t.Errorf("%s: got %v, want 401", c.name, err)
		}
	}

	// Issued before tokens_revoked_before: 401. A token issued after: accepted.
	old := sign(t, acme.Secret, jwt.MapClaims{"user_id": ana, "iat": now.Add(-10 * time.Second).Unix(), "exp": now.Add(time.Hour).Unix()})
	env.InApp(t, acme, func(ctx context.Context) error {
		_, err := users.RevokeTokens(ctx, acme.ID(), ids.UserID(ana))
		return err
	})
	if _, err := a.Authenticate(ctx, acme.APIKey, old); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Errorf("revoked token: got %v, want 401", err)
	}
	fresh := sign(t, acme.Secret, jwt.MapClaims{"user_id": ana, "iat": now.Add(2 * time.Second).Unix(), "exp": now.Add(time.Hour).Unix()})
	if _, err := a.Authenticate(ctx, acme.APIKey, fresh); err != nil {
		t.Errorf("token issued after revocation: %v", err)
	}

	// App-wide revocation.
	if err := env.Apps.RevokeTokens(ctx, acme.ID(), "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(ctx, acme.APIKey, old); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Errorf("app-revoked token: got %v, want 401", err)
	}

	// Deactivated user: 403.
	env.InApp(t, acme, func(ctx context.Context) error {
		_, err := users.Deactivate(ctx, acme.ID(), ids.UserID(ana))
		return err
	})
	later := sign(t, acme.Secret, jwt.MapClaims{"user_id": ana, "iat": now.Add(3 * time.Second).Unix(), "exp": now.Add(time.Hour).Unix()})
	if _, err := a.Authenticate(ctx, acme.APIKey, later); !errors.Is(err, auth.ErrForbidden) {
		t.Errorf("deactivated user: got %v, want 403", err)
	}
}

func TestSCN_APP_002_SecretRotation(t *testing.T) {
	ctx := context.Background()
	env, acme, a := setup(t)
	secretB, info, err := env.Apps.AddSecret(ctx, acme.ID(), "test")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	claims := jwt.MapClaims{"user_id": "u_cnry7f3a_ana", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
	withA, withB := sign(t, acme.Secret, claims), sign(t, []byte(secretB), claims)
	for name, tok := range map[string]string{"A": withA, "B": withB} {
		if _, err := a.Authenticate(ctx, acme.APIKey, tok); err != nil {
			t.Fatalf("token signed with %s: %v", name, err)
		}
	}
	var idA = info.ID
	env.InApp(t, acme, func(ctx context.Context) error {
		list, err := envSecrets(ctx, env, acme)
		for _, s := range list {
			if s.ID != info.ID {
				idA = s.ID
			}
		}
		return err
	})
	if err := env.Apps.RevokeSecret(ctx, acme.ID(), idA, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(ctx, acme.APIKey, withA); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("token signed with revoked A: got %v, want 401", err)
	}
	if _, err := a.Authenticate(ctx, acme.APIKey, withB); err != nil {
		t.Fatalf("token signed with B after revoking A: %v", err)
	}
}

func TestServerTokenAndForeignKey(t *testing.T) {
	ctx := context.Background()
	env, acme, a := setup(t)
	other := env.CreateApp(t, "other")
	srv, _ := auth.SignServerToken(acme.Secret, time.Now())
	p, err := a.Authenticate(ctx, acme.APIKey, srv)
	if err != nil || !p.Server || p.App.ID() != acme.ID() {
		t.Fatalf("server token: %v", err)
	}
	if _, err := a.Authenticate(ctx, other.APIKey, srv); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("acme server token with other's API key: got %v, want 401", err)
	}
}
