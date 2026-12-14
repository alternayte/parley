// Package hooks is the before-send hook (§12.2): its settings per channel type, the signed call, the failure
// mode and the circuit breaker. The send path gets the call as a function value from app (§4.4).
package hooks

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/outbound"
)

// Failure modes (§12.2).
const (
	FailAllow  = "allow"
	FailReject = "reject"

	DefaultTimeout = 1500 * time.Millisecond
	MaxTimeout     = 5000 * time.Millisecond

	// Circuit breaker: 20 failures in 1 minute pause the hook for 5 minutes (§12.2).
	breakerFailures = 20
	breakerWindow   = time.Minute
	breakerPause    = 5 * time.Minute
)

// Errors of the hooks feature.
var (
	ErrNotFound = errors.New("the channel type has no before-send hook")
	ErrInvalid  = errors.New("invalid hook")
)

// Input holds the settings a caller sets. A nil field keeps its value; a new hook takes the defaults.
type Input struct {
	URL          *string
	TimeoutMS    *int
	FailureMode  *string
	Enabled      *bool
	RotateSecret bool
}

func secretAAD(appID, id uuid.UUID) []byte {
	return []byte("parley:hook_secret:" + appID.String() + ":" + id.String())
}

func repo(ctx context.Context) *drel.TxRepository[Hook] {
	return drel.NewTxRepository(drel.MustFromContext(ctx), HookMeta)
}

// Get loads the hook of a channel type, in the app transaction of ctx.
func Get(ctx context.Context, appID uuid.UUID, channelType string) (*Hook, error) {
	h, err := repo(ctx).Where(drel.And(Hooks.AppID.Eq(appID), Hooks.ChannelType.Eq(channelType))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load hook: %w", err)
	}
	if h == nil {
		return nil, ErrNotFound
	}
	return h, nil
}

// Put creates or changes the hook of a channel type. strict is true for record and policy types, whose default
// failure mode is reject (§12.2). It returns the secret when it is new: at the create, or with RotateSecret.
func Put(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, channelType string, strict bool, in Input, actor string) (*Hook, string, error) {
	h, err := Get(ctx, appID, channelType)
	created := false
	if errors.Is(err, ErrNotFound) {
		if in.URL == nil {
			return nil, "", fmt.Errorf("%w: url is required", ErrInvalid)
		}
		mode := FailAllow
		if strict {
			mode = FailReject
		}
		h = &Hook{AppID: appID, ChannelType: channelType, TimeoutMS: int(DefaultTimeout.Milliseconds()), FailureMode: mode, Enabled: true}
		h.SetID(uuid.New())
		created = true
	} else if err != nil {
		return nil, "", err
	}
	changes := map[string]any{}
	if in.URL != nil {
		if err := outbound.CheckURL(*in.URL); err != nil {
			return nil, "", fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		h.URL, changes["url"] = *in.URL, *in.URL
	}
	if in.TimeoutMS != nil {
		if *in.TimeoutMS < 100 || *in.TimeoutMS > int(MaxTimeout.Milliseconds()) {
			return nil, "", fmt.Errorf("%w: timeout_ms must be 100 to 5000", ErrInvalid)
		}
		h.TimeoutMS, changes["timeout_ms"] = *in.TimeoutMS, *in.TimeoutMS
	}
	if in.FailureMode != nil {
		if *in.FailureMode != FailAllow && *in.FailureMode != FailReject {
			return nil, "", fmt.Errorf("%w: failure_mode must be allow or reject", ErrInvalid)
		}
		h.FailureMode, changes["failure_mode"] = *in.FailureMode, *in.FailureMode
	}
	if in.Enabled != nil {
		h.Enabled, changes["enabled"] = *in.Enabled, *in.Enabled
	}
	secret := ""
	if created || in.RotateSecret {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, "", fmt.Errorf("hook secret: %w", err)
		}
		secret = "hksec_" + base64.RawURLEncoding.EncodeToString(b)
		s, err := keys.Seal(ctx, appID, []byte(secret), secretAAD(appID, h.ID()))
		if err != nil {
			return nil, "", fmt.Errorf("seal hook secret: %w", err)
		}
		h.SecretCiphertext = base64.StdEncoding.EncodeToString(s.Ciphertext)
		h.SecretNonce = base64.StdEncoding.EncodeToString(s.Nonce)
		h.SecretLast4 = secret[len(secret)-4:]
		changes["secret"] = "rotated"
	}
	if created {
		repo(ctx).Add(h)
	}
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		return nil, "", fmt.Errorf("save hook: %w", err)
	}
	action := "hook.update"
	if created {
		action = "hook.create"
	}
	return h, secret, audit.App(ctx, appID, actor, action, "channel_type:"+channelType, changes)
}

// Delete removes the hook of a channel type.
func Delete(ctx context.Context, appID uuid.UUID, channelType, actor string) error {
	h, err := Get(ctx, appID, channelType)
	if err != nil {
		return err
	}
	if err := repo(ctx).Remove(h); err != nil {
		return err
	}
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		return fmt.Errorf("delete hook: %w", err)
	}
	return audit.App(ctx, appID, actor, "hook.delete", "channel_type:"+channelType, nil)
}

// Paused reports whether the circuit breaker holds the hook (§12.2).
func (h *Hook) Paused(now time.Time) bool { return h.PausedUntil != nil && h.PausedUntil.After(now) }

// Rewrite is the part of a message that a rewrite answer changes. Only these fields can change (§12.2).
type Rewrite struct {
	Text        *string           `json:"text,omitempty"`
	Custom      json.RawMessage   `json:"custom,omitempty"`
	Attachments []json.RawMessage `json:"attachments,omitempty"`
}

// HookAnswer is the decision of a hook, or of its failure mode.
type HookAnswer struct {
	Action  string   `json:"action"`
	Reason  string   `json:"reason,omitempty"`
	Message *Rewrite `json:"message,omitempty"`
	// Failed is true when the failure mode decided: the call failed, timed out or the breaker holds the hook.
	Failed bool `json:"-"`
}

// Caller calls hooks. Failures are written in transactions of their own, so a refused send keeps its count.
type Caller struct {
	DB    *db.DB
	Keys  *apps.Keyring
	Guard *outbound.Guard
	Log   *slog.Logger
	// Observe records the latency of a call and whether it failed (metrics); nil records nothing.
	Observe func(d time.Duration, failed bool)
}

// Call sends a signed body to the hook and returns its answer. A failure applies the failure mode.
func (c *Caller) Call(ctx context.Context, h *Hook, body []byte) HookAnswer {
	if h.Paused(time.Now()) {
		return c.failed(h, "the hook is paused after too many failures")
	}
	timeout := time.Duration(h.TimeoutMS) * time.Millisecond
	if timeout <= 0 || timeout > MaxTimeout {
		timeout = DefaultTimeout
	}
	start := time.Now()
	ans, err := c.post(ctx, h, body, timeout)
	if c.Observe != nil {
		c.Observe(time.Since(start), err != nil)
	}
	if err != nil {
		c.recordFailure(context.WithoutCancel(ctx), h, outbound.Describe(err))
		return c.failed(h, outbound.Describe(err))
	}
	return ans
}

// Probe calls the hook once and returns its answer or the error, with no failure mode and no count: the test
// button of the dashboard and the API (principle 5).
func (c *Caller) Probe(ctx context.Context, h *Hook, body []byte) (HookAnswer, error) {
	timeout := time.Duration(h.TimeoutMS) * time.Millisecond
	if timeout <= 0 || timeout > MaxTimeout {
		timeout = DefaultTimeout
	}
	return c.post(ctx, h, body, timeout)
}

func (c *Caller) failed(h *Hook, reason string) HookAnswer {
	if h.FailureMode == FailAllow {
		return HookAnswer{Action: "allow", Failed: true}
	}
	return HookAnswer{Action: "reject", Reason: "The message check is not available. Send the message again later.", Failed: true}
}

func (c *Caller) post(ctx context.Context, h *Hook, body []byte, timeout time.Duration) (HookAnswer, error) {
	ct, err := base64.StdEncoding.DecodeString(h.SecretCiphertext)
	if err != nil {
		return HookAnswer{}, apps.ErrDecrypt
	}
	nonce, err := base64.StdEncoding.DecodeString(h.SecretNonce)
	if err != nil {
		return HookAnswer{}, apps.ErrDecrypt
	}
	secret, err := c.Keys.Open(ctx, h.AppID, apps.Sealed{Ciphertext: ct, Nonce: nonce, KeyVersion: 1}, secretAAD(h.AppID, h.ID()))
	if err != nil {
		return HookAnswer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(body))
	if err != nil {
		return HookAnswer{}, err
	}
	ts := time.Now().Unix()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Parley-Hooks/1")
	req.Header.Set("X-Parley-Signature", outbound.Sign(secret, ts, body))
	req.Header.Set("X-Parley-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Parley-Hook-Id", h.ID().String())
	res, err := c.Guard.Client(timeout, -1).Do(req)
	if err != nil {
		return HookAnswer{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 256<<10))
	if err != nil {
		return HookAnswer{}, err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return HookAnswer{}, fmt.Errorf("the hook answered %d", res.StatusCode)
	}
	var a HookAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		return HookAnswer{}, fmt.Errorf("the hook answer is not JSON: %w", err)
	}
	switch a.Action {
	case "allow", "reject":
	case "rewrite":
		if a.Message == nil {
			return HookAnswer{}, errors.New("a rewrite answer has no message")
		}
	default:
		return HookAnswer{}, fmt.Errorf("the hook answer has the action %q; use allow, reject or rewrite", a.Action)
	}
	if len(a.Reason) > 500 {
		a.Reason = a.Reason[:500]
	}
	return a, nil
}

// recordFailure counts a failure in the current one-minute window and pauses the hook at the 20th (§12.2).
func (c *Caller) recordFailure(ctx context.Context, h *Hook, reason string) {
	err := c.DB.InApp(ctx, h.AppID, func(ctx context.Context) error {
		var failures int
		err := drel.MustFromContext(ctx).QueryRow(ctx, `
			UPDATE hooks SET
				failures = CASE WHEN window_start > now() - make_interval(secs => $3) THEN failures + 1 ELSE 1 END,
				window_start = CASE WHEN window_start > now() - make_interval(secs => $3) THEN window_start ELSE now() END,
				last_error = $4, last_failure_at = now(), updated_at = now()
			WHERE app_id = $1 AND id = $2 RETURNING failures`, h.AppID, h.ID(), breakerWindow.Seconds(), reason).Scan(&failures)
		if err != nil || failures < breakerFailures {
			return err
		}
		n, err := drel.MustFromContext(ctx).Exec(ctx, `
			UPDATE hooks SET paused_until = now() + make_interval(secs => $3), failures = 0, window_start = NULL
			WHERE app_id = $1 AND id = $2 AND (paused_until IS NULL OR paused_until < now())`, h.AppID, h.ID(), breakerPause.Seconds())
		if err != nil || n == 0 {
			return err
		}
		return audit.App(ctx, h.AppID, "system", "hook.paused", "channel_type:"+h.ChannelType,
			map[string]any{"failures": failures, "minutes": breakerPause.Minutes()})
	})
	if err != nil {
		c.Log.Error("record a hook failure", "app_id", h.AppID, "error", err)
	}
}
