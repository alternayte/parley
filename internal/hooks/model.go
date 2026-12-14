package hooks

import (
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

// Hook is the before-send hook of one channel type (§12.2). The secret is encrypted under the app data key (D-13).
type Hook struct {
	drel.Model[uuid.UUID] `db:"table=hooks"`
	AppID                 uuid.UUID  `db:"app_id,unique_index=hooks_app_type"`
	ChannelType           string     `db:"channel_type,unique_index=hooks_app_type"`
	URL                   string     `db:"url"`
	SecretCiphertext      string     `db:"secret_ciphertext"`
	SecretNonce           string     `db:"secret_nonce"`
	SecretLast4           string     `db:"secret_last4"`
	TimeoutMS             int        `db:"timeout_ms"`
	FailureMode           string     `db:"failure_mode"`
	Enabled               bool       `db:"enabled"`
	Failures              int        `db:"failures"`
	WindowStart           *time.Time `db:"window_start"`
	PausedUntil           *time.Time `db:"paused_until"`
	LastError             string     `db:"last_error"`
	LastFailureAt         *time.Time `db:"last_failure_at"`
}

func init() { drel.SetKeyGenerator(HookMeta, func() any { return uuid.New() }) }
