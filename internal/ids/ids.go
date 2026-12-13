// Package ids holds the strong ID types of Parley.
//
// A raw string becomes a UserID only at the API edge, through ParseUserID.
package ids

import (
	"errors"
	"fmt"
	"regexp"
	"unicode/utf8"

	"github.com/google/uuid"
)

// UserID is a customer-chosen user identifier inside one app.
type UserID string

// AppID identifies an app (tenant) of an instance.
type AppID = uuid.UUID

// ErrInvalidUserID is returned for an empty or too long user ID.
var ErrInvalidUserID = errors.New("invalid user id")

// MaxUserIDLen is the longest user ID in characters (§5 users.id).
const MaxUserIDLen = 255

// ParseUserID validates a raw user ID from a request.
func ParseUserID(s string) (UserID, error) {
	if s == "" || utf8.RuneCountInString(s) > MaxUserIDLen || !utf8.ValidString(s) {
		return "", fmt.Errorf("%w: %d characters", ErrInvalidUserID, utf8.RuneCountInString(s))
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: control character", ErrInvalidUserID)
		}
	}
	return UserID(s), nil
}

// String returns the raw ID.
func (u UserID) String() string { return string(u) }

// ChannelIDPattern is the rule for channel IDs (§7.1).
var ChannelIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// TypeNamePattern is the rule for channel type names.
var TypeNamePattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// CID is a channel identifier "<type>:<id>".
type CID string

// NewCID builds a CID after validating both parts.
func NewCID(typ, id string) (CID, error) {
	if !TypeNamePattern.MatchString(typ) {
		return "", fmt.Errorf("invalid channel type %q", typ)
	}
	if !ChannelIDPattern.MatchString(id) {
		return "", fmt.Errorf("invalid channel id")
	}
	return CID(typ + ":" + id), nil
}

// Split returns the type and the ID of a CID.
func (c CID) Split() (typ, id string) {
	for i := 0; i < len(c); i++ {
		if c[i] == ':' {
			return string(c[:i]), string(c[i+1:])
		}
	}
	return "", string(c)
}

// String returns the raw CID.
func (c CID) String() string { return string(c) }
