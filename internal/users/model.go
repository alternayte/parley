package users

import (
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/db"
)

// Key is the primary key of a user: (app_id, id).
type Key struct {
	AppID uuid.UUID `db:"app_id"`
	ID    string    `db:"id"`
}

// User is a person or bot inside one app (§5 users).
type User struct {
	drel.Model[Key]     `db:"table=users"`
	Name                string     `db:"name"`
	Image               string     `db:"image"`
	Role                string     `db:"role"`
	Custom              db.JSON    `db:"custom"`
	Email               string     `db:"email"`
	Locale              string     `db:"locale"`
	Invisible           bool       `db:"invisible"`
	DeactivatedAt       *time.Time `db:"deactivated_at"`
	DeletedAt           *time.Time `db:"deleted_at"`
	TokensRevokedBefore *time.Time `db:"tokens_revoked_before"`
	LastActiveAt        *time.Time `db:"last_active_at"`
	LegalHold           bool       `db:"legal_hold"`
}
