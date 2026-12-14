package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/outbound"
)

// JWKS cache rules (§6.2).
const (
	jwksTTL     = 10 * time.Minute
	jwksRefetch = time.Minute
	jwksMaxBody = 1 << 20
)

// jwksAlgs are the algorithms of user tokens in JWKS mode. HS256 and none are refused.
var jwksAlgs = []string{"RS256", "ES256", "EdDSA"}

// ErrJWKS is a failure to fetch or read a JWKS document.
var ErrJWKS = errors.New("the JWKS document cannot be used")

// JWKS fetches and caches the key sets of identity providers. Every fetch goes through the outbound guard (SI-12).
type JWKS struct {
	Guard *outbound.Guard
	Now   func() time.Time

	mu   sync.Mutex
	sets map[string]*keySet
}

type keySet struct {
	keys    map[string]any
	fetched time.Time
	tried   time.Time // the last fetch, successful or not
	fetch   sync.Mutex
}

func (j *JWKS) now() time.Time {
	if j.Now != nil {
		return j.Now()
	}
	return time.Now()
}

func (j *JWKS) set(url string) *keySet {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.sets == nil {
		j.sets = map[string]*keySet{}
	}
	ks := j.sets[url]
	if ks == nil {
		ks = &keySet{}
		j.sets[url] = ks
	}
	return ks
}

// Key returns the key with kid from the key set at url. It fetches when the cache is older than 10 minutes, and at
// most once a minute for an unknown kid.
func (j *JWKS) Key(ctx context.Context, url, kid string) (any, error) {
	ks := j.set(url)
	ks.fetch.Lock()
	defer ks.fetch.Unlock()
	now := j.now()
	stale := ks.keys == nil || now.Sub(ks.fetched) > jwksTTL
	if !stale {
		if k, ok := ks.keys[kid]; ok {
			return k, nil
		}
		if now.Sub(ks.tried) < jwksRefetch {
			return nil, fail("unknown kid")
		}
	}
	ks.tried = now
	keys, err := j.Fetch(ctx, url)
	if err != nil {
		if ks.keys != nil {
			if k, ok := ks.keys[kid]; ok {
				return k, nil // the provider is down: the cached key still works
			}
		}
		return nil, fail("the JWKS document cannot be fetched")
	}
	ks.keys, ks.fetched = keys, now
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, fail("unknown kid")
}

// Fetch reads a JWKS document and returns its usable keys by kid.
func (j *JWKS) Fetch(ctx context.Context, url string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrJWKS, err)
	}
	req.Header.Set("Accept", "application/json")
	res, err := j.Guard.Client(5*time.Second, 3).Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrJWKS, outbound.Describe(err))
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: the URL answered HTTP %d", ErrJWKS, res.StatusCode)
	}
	var doc struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, jwksMaxBody)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: the answer is not a JWKS document", ErrJWKS)
	}
	keys := map[string]any{}
	for _, k := range doc.Keys {
		if k.Kid == "" || (k.Use != "" && k.Use != "sig") {
			continue
		}
		if pub, err := k.public(); err == nil {
			keys[k.Kid] = pub
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: the document holds no RSA, P-256 or Ed25519 signing key with a kid", ErrJWKS)
	}
	return keys, nil
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Crv string `json:"crv"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func b64(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

func (k jwk) public() (any, error) {
	switch k.Kty {
	case "RSA":
		n, err1 := b64(k.N)
		e, err2 := b64(k.E)
		if err1 != nil || err2 != nil || len(n) < 256 {
			return nil, errors.New("bad RSA key")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}, nil
	case "EC":
		x, err1 := b64(k.X)
		y, err2 := b64(k.Y)
		if k.Crv != "P-256" || err1 != nil || err2 != nil || len(x) != 32 || len(y) != 32 {
			return nil, errors.New("bad EC key")
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
		if err != nil {
			return nil, errors.New("bad EC key")
		}
		return pub, nil
	case "OKP":
		x, err := b64(k.X)
		if k.Crv != "Ed25519" || err != nil || len(x) != ed25519.PublicKeySize {
			return nil, errors.New("bad OKP key")
		}
		return ed25519.PublicKey(x), nil
	}
	return nil, errors.New("unsupported key type")
}

// VerifyJWKS checks a user token from the app's identity provider. A server claim is ignored: a JWKS token is never
// a server token (D-11).
func (j *JWKS) VerifyJWKS(ctx context.Context, raw string, s apps.Settings, now time.Time) (Claims, error) {
	cfg := s.JWKS
	claim := cfg.UserIDClaim
	if claim == "" {
		claim = "sub"
	}
	mc := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(raw, mc, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, fail("the token has no kid")
		}
		return j.Key(ctx, cfg.URL, kid)
	}, jwt.WithValidMethods(jwksAlgs), jwt.WithIssuer(cfg.Issuer), jwt.WithAudience(cfg.Audience),
		jwt.WithLeeway(Leeway), jwt.WithTimeFunc(func() time.Time { return now }))
	if err != nil {
		if errors.Is(err, ErrUnauthenticated) {
			return Claims{}, err
		}
		switch {
		case errors.Is(err, jwt.ErrTokenInvalidAudience):
			return Claims{}, fail("wrong audience")
		case errors.Is(err, jwt.ErrTokenInvalidIssuer):
			return Claims{}, fail("wrong issuer")
		}
		return Claims{}, fail(tokenReason(err))
	}
	uid, _ := mc[claim].(string)
	c := tokenClaims{UserID: uid}
	if exp, err := mc.GetExpirationTime(); err == nil {
		c.ExpiresAt = exp
	}
	if iat, err := mc.GetIssuedAt(); err == nil {
		c.IssuedAt = iat
	}
	return checkClaims(c, s, now)
}
