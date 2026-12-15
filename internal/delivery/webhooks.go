package delivery

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/outbound"
)

// Webhook states and disclosure modes (§12.1).
const (
	StatusActive   = "active"
	StatusPaused   = "paused"
	StatusDisabled = "disabled"

	DisclosureFull    = "full"
	DisclosureHandles = "handles"

	// MaxWebhooks is the most webhooks that the app limit webhooks_per_app may allow (Appendix B.1).
	MaxWebhooks = 10
)

// Errors of the webhook feature.
var (
	ErrNotFound       = errors.New("webhook not found")
	ErrInvalidWebhook = errors.New("invalid webhook")
	ErrTooMany        = errors.New("too many webhooks")
)

// WebhookInput holds the fields of a webhook that a caller sets. A nil field is not changed by Update.
type WebhookInput struct {
	URL        *string
	Events     []string // nil: no change; empty: every event
	Disclosure *string
	Status     *string // active, paused or disabled
}

func secretAAD(appID, id uuid.UUID) []byte {
	return []byte("parley:webhook_secret:" + appID.String() + ":" + id.String())
}

// ValidURL checks the form of a webhook URL (SI-12 checks the address at the call).
func ValidURL(raw string) error {
	if err := outbound.CheckURL(raw); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidWebhook, err)
	}
	return nil
}

// Matches reports whether an event kind matches a webhook filter. An empty filter matches every kind.
func Matches(filter []string, k events.Kind) bool {
	return len(filter) == 0 || events.MatchAny(filter, k)
}

func (in WebhookInput) validate() error {
	if in.URL != nil {
		if err := ValidURL(*in.URL); err != nil {
			return err
		}
	}
	for _, p := range in.Events {
		if !events.ValidPattern(p) {
			return fmt.Errorf("%w: events: %q is not an event type or a pattern such as message.*", ErrInvalidWebhook, p)
		}
	}
	if len(in.Events) > 50 {
		return fmt.Errorf("%w: events holds at most 50 entries", ErrInvalidWebhook)
	}
	if in.Disclosure != nil && *in.Disclosure != DisclosureFull && *in.Disclosure != DisclosureHandles {
		return fmt.Errorf("%w: disclosure must be full or handles", ErrInvalidWebhook)
	}
	if in.Status != nil && !slices.Contains([]string{StatusActive, StatusPaused, StatusDisabled}, *in.Status) {
		return fmt.Errorf("%w: status must be active, paused or disabled", ErrInvalidWebhook)
	}
	return nil
}

func repo(ctx context.Context) *drel.TxRepository[Webhook] {
	return drel.NewTxRepository(drel.MustFromContext(ctx), WebhookMeta)
}

// CreateWebhook adds a webhook with a new secret, in the app transaction of ctx. It returns the secret once.
func CreateWebhook(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, in WebhookInput, actor string) (*Webhook, string, error) {
	if in.URL == nil {
		return nil, "", fmt.Errorf("%w: url is required", ErrInvalidWebhook)
	}
	if err := in.validate(); err != nil {
		return nil, "", err
	}
	n, err := repo(ctx).Where(Webhooks.AppID.Eq(appID)).Count(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("count webhooks: %w", err)
	}
	app, err := apps.Get(ctx, appID)
	if err != nil {
		return nil, "", err
	}
	limit := app.Settings.Limits.WebhooksPerApp
	if limit < 0 || limit > MaxWebhooks {
		limit = MaxWebhooks
	}
	if n >= limit {
		return nil, "", ErrTooMany
	}
	w := &Webhook{AppID: appID, URL: *in.URL, Events: []string{}, Disclosure: DisclosureFull, Status: StatusActive}
	w.SetID(uuid.New())
	if in.Events != nil {
		w.Events = in.Events
	}
	if in.Disclosure != nil {
		w.Disclosure = *in.Disclosure
	}
	secret, err := newSecret()
	if err != nil {
		return nil, "", err
	}
	if err := sealSecret(ctx, keys, w, secret); err != nil {
		return nil, "", err
	}
	repo(ctx).Add(w)
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		return nil, "", fmt.Errorf("insert webhook: %w", err)
	}
	return w, secret, audit.App(ctx, appID, actor, "webhook.create", "webhook:"+w.ID().String(),
		map[string]any{"url": w.URL, "events": w.Events, "disclosure": w.Disclosure})
}

func newSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("webhook secret: %w", err)
	}
	return "whsec_" + base64.RawURLEncoding.EncodeToString(b), nil
}

func sealSecret(ctx context.Context, keys *apps.Keyring, w *Webhook, secret string) error {
	s, err := keys.Seal(ctx, w.AppID, []byte(secret), secretAAD(w.AppID, w.ID()))
	if err != nil {
		return fmt.Errorf("seal webhook secret: %w", err)
	}
	w.SecretCiphertext = base64.StdEncoding.EncodeToString(s.Ciphertext)
	w.SecretNonce = base64.StdEncoding.EncodeToString(s.Nonce)
	w.SecretLast4 = secret[len(secret)-4:]
	return nil
}

// Secret decrypts the signing secret of a webhook.
func Secret(ctx context.Context, keys *apps.Keyring, w *Webhook) ([]byte, error) {
	ct, err := base64.StdEncoding.DecodeString(w.SecretCiphertext)
	if err != nil {
		return nil, apps.ErrDecrypt
	}
	nonce, err := base64.StdEncoding.DecodeString(w.SecretNonce)
	if err != nil {
		return nil, apps.ErrDecrypt
	}
	return keys.Open(ctx, w.AppID, apps.Sealed{Ciphertext: ct, Nonce: nonce, KeyVersion: 1}, secretAAD(w.AppID, w.ID()))
}

// GetWebhook loads one webhook of the app of the transaction.
func GetWebhook(ctx context.Context, appID, id uuid.UUID) (*Webhook, error) {
	w, err := repo(ctx).Where(drel.And(Webhooks.AppID.Eq(appID), Webhooks.ID.Eq(id))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load webhook: %w", err)
	}
	if w == nil {
		return nil, ErrNotFound
	}
	return w, nil
}

// ListWebhooks returns the webhooks of an app, oldest first.
func ListWebhooks(ctx context.Context, appID uuid.UUID) ([]*Webhook, error) {
	list, err := repo(ctx).AsNoTracking().Where(Webhooks.AppID.Eq(appID)).OrderBy(Webhooks.CreatedAt.Asc()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list webhooks: %w", err)
	}
	return list, nil
}

// UpdateWebhook changes the fields set in in. A change to active resumes a paused webhook and resets its failure
// count.
func UpdateWebhook(ctx context.Context, appID, id uuid.UUID, in WebhookInput, actor string) (*Webhook, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	w, err := GetWebhook(ctx, appID, id)
	if err != nil {
		return nil, err
	}
	changes := map[string]any{}
	if in.URL != nil && *in.URL != w.URL {
		w.URL, changes["url"] = *in.URL, *in.URL
	}
	if in.Events != nil && !slices.Equal(in.Events, w.Events) {
		w.Events, changes["events"] = in.Events, in.Events
	}
	if in.Disclosure != nil && *in.Disclosure != w.Disclosure {
		w.Disclosure, changes["disclosure"] = *in.Disclosure, *in.Disclosure
	}
	if in.Status != nil && *in.Status != w.Status {
		w.Status, changes["status"] = *in.Status, *in.Status
		switch w.Status {
		case StatusActive:
			w.ConsecutiveFailures, w.PausedAt = 0, nil
		case StatusPaused:
			now := time.Now()
			w.PausedAt = &now
		}
	}
	if len(changes) == 0 {
		return w, nil
	}
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		return nil, fmt.Errorf("update webhook: %w", err)
	}
	return w, audit.App(ctx, appID, actor, "webhook.update", "webhook:"+id.String(), changes)
}

// DeleteWebhook removes a webhook. Its pending deliveries deliver nothing.
func DeleteWebhook(ctx context.Context, appID, id uuid.UUID, actor string) error {
	w, err := GetWebhook(ctx, appID, id)
	if err != nil {
		return err
	}
	if err := repo(ctx).Remove(w); err != nil {
		return fmt.Errorf("delete webhook: %w", err)
	}
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		return fmt.Errorf("delete webhook: %w", err)
	}
	return audit.App(ctx, appID, actor, "webhook.delete", "webhook:"+id.String(), map[string]any{"url": w.URL})
}

// Sign returns the X-Parley-Signature value (§12.1).
func Sign(secret []byte, timestamp int64, body []byte) string {
	return outbound.Sign(secret, timestamp, body)
}
