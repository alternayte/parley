//go:build ee

package licence

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"
)

func TestSCN_EE_001_LicenceKeys(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	sign := func(expires time.Time) LicenceClaims {
		key, err := Sign(LicenceClaims{Customer: "acme", Apps: 5, MAUCap: 10000, Features: []string{FeatureSSO, FeatureEDiscovery},
			Issued: now.AddDate(-1, 0, 0), Expires: expires}, priv)
		if err != nil {
			t.Fatal(err)
		}
		c, err := Verify(key, pub)
		if err != nil {
			t.Fatalf("a signed key does not verify: %v", err)
		}
		return c
	}
	for _, tc := range []struct {
		name    string
		expires time.Time
		state   State
		use     Use
	}{
		{"valid", now.AddDate(0, 1, 0), StateActive, UseWrite},
		{"expired within grace", now.Add(-13 * 24 * time.Hour), StateGrace, UseWrite},
		{"expired after grace", now.Add(-15 * 24 * time.Hour), StateReadOnly, UseRead},
	} {
		c := sign(tc.expires)
		if got := c.State(now); got != tc.state {
			t.Errorf("%s: state %s, want %s", tc.name, got, tc.state)
		}
		if got := c.Allow(FeatureSSO, now); got != tc.use {
			t.Errorf("%s: sso use %d, want %d", tc.name, got, tc.use)
		}
		if got := c.Allow(FeatureSCIM, now); got != UseOff {
			t.Errorf("%s: a feature that the key does not name is %d, want off", tc.name, got)
		}
	}
	if (LicenceClaims{}).State(now) != StateNone || (LicenceClaims{}).Allow(FeatureSSO, now) != UseOff {
		t.Error("no key must turn every feature off")
	}

	key, err := Sign(LicenceClaims{Customer: "acme", Features: AllFeatures, Expires: now.AddDate(1, 0, 0)}, priv)
	if err != nil {
		t.Fatal(err)
	}
	body, sig, _ := strings.Cut(strings.TrimPrefix(key, Prefix), ".")
	changed := Prefix + body[:len(body)-2] + "x" + body[len(body)-1:] + "." + sig
	flip := "A" // a first character that differs from the signature's, which is random
	if sig[0] == 'A' {
		flip = "B"
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	for name, k := range map[string]string{
		"changed claims":    changed,
		"changed signature": Prefix + body + "." + flip + sig[1:],
		"no prefix":         strings.TrimPrefix(key, Prefix),
		"empty":             "",
	} {
		if _, err := Verify(k, pub); err == nil {
			t.Errorf("%s: verifies, want an error", name)
		}
	}
	if _, err := Verify(key, other); err == nil {
		t.Error("a key verifies with another public key")
	}
	if _, err := Verify(key, PublicKey()); err == nil {
		t.Error("a test key verifies with the built-in public key")
	}
}
