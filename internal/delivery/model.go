package delivery

import (
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

// Webhook is one webhook of an app (§12.1). The secret is encrypted under the app data key (D-13).
type Webhook struct {
	drel.Model[uuid.UUID] `db:"table=webhooks"`
	AppID                 uuid.UUID  `db:"app_id,index"`
	URL                   string     `db:"url"`
	Events                []string   `db:"events,type=text[]"`
	Disclosure            string     `db:"disclosure"`
	SecretCiphertext      string     `db:"secret_ciphertext"`
	SecretNonce           string     `db:"secret_nonce"`
	SecretLast4           string     `db:"secret_last4"`
	Status                string     `db:"status"`
	ConsecutiveFailures   int        `db:"consecutive_failures"`
	PausedAt              *time.Time `db:"paused_at"`
}

func init() { drel.SetKeyGenerator(WebhookMeta, func() any { return uuid.New() }) }
