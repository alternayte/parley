// Package idp is the fake JWKS identity provider of the test fixtures: it serves a JWKS document, signs user tokens
// with RS256, ES256 and EdDSA keys, and counts fetches.
package idp

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"

	"github.com/golang-jwt/jwt/v5"
)

// Key is one signing key of the provider.
type Key struct {
	Kid    string
	Method jwt.SigningMethod
	Signer crypto.Signer
}

// IdP is a running fake identity provider.
type IdP struct {
	*httptest.Server
	mu        sync.Mutex
	published []Key
	fetches   atomic.Int64
}

// New starts a provider that publishes one key of each algorithm: kids rs1, es1, ed1.
func New() *IdP {
	rsk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	eck, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	_, edk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	p := &IdP{published: []Key{
		{Kid: "rs1", Method: jwt.SigningMethodRS256, Signer: rsk},
		{Kid: "es1", Method: jwt.SigningMethodES256, Signer: eck},
		{Kid: "ed1", Method: jwt.SigningMethodEdDSA, Signer: edk},
	}}
	p.Server = httptest.NewServer(http.HandlerFunc(p.serve))
	return p
}

// JWKSURL is the URL of the JWKS document.
func (p *IdP) JWKSURL() string { return p.URL + "/.well-known/jwks.json" }

// Fetches returns how many times the JWKS document was fetched.
func (p *IdP) Fetches() int64 { return p.fetches.Load() }

// Publish adds a key to the document (a rotation).
func (p *IdP) Publish(k Key) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, k)
}

// NewRSAKey makes an RS256 key that is not published yet.
func NewRSAKey(kid string) Key {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return Key{Kid: kid, Method: jwt.SigningMethodRS256, Signer: k}
}

// Key returns a published key by kid.
func (p *IdP) Key(kid string) Key {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range p.published {
		if k.Kid == kid {
			return k
		}
	}
	panic("idp: no key " + kid)
}

// Sign signs claims with a key; the header carries its kid.
func Sign(k Key, claims jwt.MapClaims) string {
	t := jwt.NewWithClaims(k.Method, claims)
	t.Header["kid"] = k.Kid
	s, err := t.SignedString(k.Signer)
	if err != nil {
		panic(err)
	}
	return s
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func pad32(n *big.Int) []byte {
	out := make([]byte, 32)
	return n.FillBytes(out)
}

func (p *IdP) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/.well-known/jwks.json" {
		http.NotFound(w, r)
		return
	}
	p.fetches.Add(1)
	p.mu.Lock()
	keys := make([]map[string]string, 0, len(p.published))
	for _, k := range p.published {
		switch pub := k.Signer.Public().(type) {
		case *rsa.PublicKey:
			keys = append(keys, map[string]string{"kty": "RSA", "kid": k.Kid, "use": "sig", "alg": "RS256",
				"n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes())})
		case *ecdsa.PublicKey:
			raw, _ := pub.Bytes()
			x, y := new(big.Int).SetBytes(raw[1:33]), new(big.Int).SetBytes(raw[33:])
			keys = append(keys, map[string]string{"kty": "EC", "kid": k.Kid, "use": "sig", "alg": "ES256", "crv": "P-256",
				"x": b64(pad32(x)), "y": b64(pad32(y))})
		case ed25519.PublicKey:
			keys = append(keys, map[string]string{"kty": "OKP", "kid": k.Kid, "use": "sig", "alg": "EdDSA", "crv": "Ed25519", "x": b64(pub)})
		}
	}
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
}
