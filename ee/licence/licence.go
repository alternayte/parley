//go:build ee

// Package licence verifies Parley Enterprise licence keys offline (REQ-EE-001). A key is Ed25519-signed JSON; the
// public key is in the binary, and no check calls out.
package licence

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Prefix starts every licence key.
const Prefix = "parley-lic-v1."

// Grace is the time after expiry in which the features stay on, with a warning.
const Grace = 14 * 24 * time.Hour

// Features that a key can turn on.
const (
	FeatureSSO         = "sso"
	FeatureSCIM        = "scim"
	FeatureAuditExport = "audit_export"
	FeatureEDiscovery  = "ediscovery"
)

// AllFeatures lists every feature.
var AllFeatures = []string{FeatureSSO, FeatureSCIM, FeatureAuditExport, FeatureEDiscovery}

// LicenceClaims is the signed content of a key.
type LicenceClaims struct {
	Customer string    `json:"customer" doc:"The licensee"`
	Apps     int       `json:"apps" doc:"Maximum number of apps; 0 means no limit"`
	MAUCap   int       `json:"mau_cap" doc:"Maximum monthly active users of the instance; 0 means no limit"`
	Features []string  `json:"features" doc:"Enterprise features that the key turns on"`
	Issued   time.Time `json:"issued"`
	Expires  time.Time `json:"expires"`
}

// State is what a key allows at a time.
type State string

const (
	StateNone     State = "none"      // no key: Enterprise features are off
	StateActive   State = "active"    // features on
	StateGrace    State = "grace"     // expired less than Grace ago: features on, with a warning
	StateReadOnly State = "read_only" // expired longer ago: Enterprise data reads only, no changes
)

// ErrInvalid is a key that does not verify.
var ErrInvalid = errors.New("the licence key does not verify: it is changed, damaged or not a Parley key")

// Sign makes a key from claims with the private key. Only the licence issuer has the private key.
func Sign(c LicenceClaims, priv ed25519.PrivateKey) (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	sig := ed25519.Sign(priv, append([]byte(Prefix), raw...))
	return Prefix + base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// Verify checks the signature of key with pub and returns its claims.
func Verify(key string, pub ed25519.PublicKey) (LicenceClaims, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(key), Prefix)
	if !ok {
		return LicenceClaims{}, ErrInvalid
	}
	body, sigText, ok := strings.Cut(rest, ".")
	if !ok {
		return LicenceClaims{}, ErrInvalid
	}
	raw, err1 := base64.RawURLEncoding.DecodeString(body)
	sig, err2 := base64.RawURLEncoding.DecodeString(sigText)
	if err1 != nil || err2 != nil || len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, append([]byte(Prefix), raw...), sig) {
		return LicenceClaims{}, ErrInvalid
	}
	var c LicenceClaims
	if err := json.Unmarshal(raw, &c); err != nil {
		return LicenceClaims{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if c.Expires.IsZero() {
		return LicenceClaims{}, fmt.Errorf("%w: it has no expiry", ErrInvalid)
	}
	return c, nil
}

// State returns the state of the claims at now.
func (c LicenceClaims) State(now time.Time) State {
	switch {
	case c.Expires.IsZero():
		return StateNone
	case now.Before(c.Expires):
		return StateActive
	case now.Before(c.Expires.Add(Grace)):
		return StateGrace
	}
	return StateReadOnly
}

// Has reports whether the key names feature.
func (c LicenceClaims) Has(feature string) bool { return slices.Contains(c.Features, feature) }

// Use is what a feature may do at now.
type Use int

const (
	UseOff   Use = iota // the feature is not licensed
	UseRead             // reads only (after the grace period)
	UseWrite            // reads and changes
)

// Allow returns what feature may do at now.
func (c LicenceClaims) Allow(feature string, now time.Time) Use {
	if !c.Has(feature) {
		return UseOff
	}
	switch c.State(now) {
	case StateActive, StateGrace:
		return UseWrite
	case StateReadOnly:
		return UseRead
	}
	return UseOff
}

// publicKey verifies the keys that the Parley licence issuer signs.
var publicKey = mustKey("LTY4+q4sXArKIL75k9Ni8TmDN+C05e4Im9GLOJuyWDk=")

func mustKey(b64 string) ed25519.PublicKey {
	k, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(k) != ed25519.PublicKeySize {
		panic("licence: the built-in public key is damaged")
	}
	return k
}

// PublicKey returns the built-in public key.
func PublicKey() ed25519.PublicKey { return publicKey }
