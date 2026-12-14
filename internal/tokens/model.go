package tokens

import (
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

// Token is an access token for the management API (§15.5). Only the SHA-256 hash of the secret is stored (SI-22).
type Token struct {
	drel.Model[uuid.UUID] `db:"table=access_tokens"`
	AppID                 *uuid.UUID `db:"app_id,index"` // nil: an instance token
	Name                  string     `db:"name"`
	Kind                  string     `db:"kind"`
	Scopes                []string   `db:"scopes,type=text[]"`
	Hash                  string     `db:"hash,unique"`
	Prefix                string     `db:"prefix"`
	CreatedBy             string     `db:"created_by"`
	ExpiresAt             time.Time  `db:"expires_at"`
	RevokedAt             *time.Time `db:"revoked_at"`
	LastUsedAt            *time.Time `db:"last_used_at"`
}

func init() { drel.SetKeyGenerator(TokenMeta, func() any { return uuid.New() }) }
