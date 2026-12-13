package apps

import (
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/db"
)

// App is a tenant of the instance. apps is an instance table (no app_id, no RLS).
type App struct {
	drel.Model[uuid.UUID] `db:"table=apps"`
	Name                  string     `db:"name"`
	APIKey                string     `db:"api_key,unique"`
	Status                string     `db:"status"`
	Settings              Settings   `db:"settings"`
	SettingsRevision      int        `db:"settings_revision"`
	TokensRevokedAt       *time.Time `db:"tokens_revoked_at"`
	DeletedAt             *time.Time `db:"deleted_at"`
}

// AppSecret is one signing secret of an app, encrypted under the app data key.
type AppSecret struct {
	drel.Model[uuid.UUID] `db:"table=app_secrets"`
	AppID                 uuid.UUID  `db:"app_id,index"`
	Ciphertext            string     `db:"ciphertext"`
	Nonce                 string     `db:"nonce"`
	KeyVersion            int        `db:"key_version"`
	Last4                 string     `db:"last4"`
	RevokedAt             *time.Time `db:"revoked_at"`
}

// DataKey is a per-app (or, with a nil AppID, the instance) data key wrapped by the master key (D-13).
type DataKey struct {
	drel.Model[uuid.UUID] `db:"table=data_keys"`
	AppID                 *uuid.UUID `db:"app_id,unique"`
	WrappedKey            string     `db:"wrapped_key"`
	Nonce                 string     `db:"nonce"`
	KeyVersion            int        `db:"key_version"`
}

// SettingChange is one row of the settings history (REQ-CORE-007).
type SettingChange struct {
	drel.Model[uuid.UUID] `db:"table=settings_history"`
	Scope                 string     `db:"scope"`
	AppID                 *uuid.UUID `db:"app_id,index"`
	Key                   string     `db:"key"`
	Old                   db.JSON    `db:"old"`
	New                   db.JSON    `db:"new"`
	Revision              int        `db:"revision"`
	ChangedBy             string     `db:"changed_by"`
}
