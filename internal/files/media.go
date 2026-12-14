package files

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
)

// The media proxy of §11.3: a preview image that Parley fetched, cleaned and stored, served through
// GET /v1/media/{signed-id}. The ID holds the app and the SHA-256 of the clean image, and an HMAC with the app's
// "media" key; an <img> tag can load it without a token.

// MediaMaxSize is the largest preview image that Parley fetches (§11.3).
const MediaMaxSize = 2 << 20

// ErrBadMediaID is a media ID that does not parse or whose signature is wrong.
var ErrBadMediaID = errors.New("media not found")

// MediaKey is where a media image lives in the object store.
func MediaKey(appID uuid.UUID, sha string) string { return "media/" + appID.String() + "/" + sha }

const mediaPurpose = "media"

func mediaMAC(key []byte, payload []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(payload)
	return m.Sum(nil)[:16]
}

// MediaID signs the ID of a stored media image.
func MediaID(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, sha string) (string, error) {
	sum, err := hex.DecodeString(sha)
	if err != nil || len(sum) != sha256.Size {
		return "", ErrBadMediaID
	}
	key, err := keys.Derive(ctx, appID, mediaPurpose)
	if err != nil {
		return "", err
	}
	payload := append(appID[:], sum...)
	enc := base64.RawURLEncoding
	return enc.EncodeToString(payload) + "." + enc.EncodeToString(mediaMAC(key, payload)), nil
}

// ParseMediaID checks a signed media ID and returns its app and image hash.
func ParseMediaID(ctx context.Context, keys *apps.Keyring, id string) (uuid.UUID, string, error) {
	p, s, ok := strings.Cut(id, ".")
	enc := base64.RawURLEncoding
	payload, err1 := enc.DecodeString(p)
	sig, err2 := enc.DecodeString(s)
	if !ok || err1 != nil || err2 != nil || len(payload) != 16+sha256.Size {
		return uuid.Nil, "", ErrBadMediaID
	}
	appID, _ := uuid.FromBytes(payload[:16])
	key, err := keys.Derive(ctx, appID, mediaPurpose)
	if err != nil {
		return uuid.Nil, "", ErrBadMediaID
	}
	if !hmac.Equal(sig, mediaMAC(key, payload)) {
		return uuid.Nil, "", ErrBadMediaID
	}
	return appID, hex.EncodeToString(payload[16:]), nil
}
