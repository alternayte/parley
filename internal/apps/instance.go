package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/events"
)

// Bridges are the operator bridges of the instance (§12.3).
type Bridges struct {
	// Events lists event types or patterns such as message.*; empty writes no bridge rows.
	Events []string `json:"events"`
}

// Ingest is the operator ingest surface (§12.4).
type Ingest struct {
	// Apps lists the app IDs that ingest commands may act on; empty turns ingest off.
	Apps []string `json:"apps"`
}

// Delivery holds the instance limits of the deliver endpoint (§12.1).
type Delivery struct {
	// WebhookConcurrencyPerApp is the number of customer calls in flight per app on each node.
	WebhookConcurrencyPerApp int `json:"webhook_concurrency_per_app"`
}

// InstanceSettings are the versioned settings of the instance.
type InstanceSettings struct {
	Bridges  Bridges  `json:"bridges"`
	Ingest   Ingest   `json:"ingest"`
	Delivery Delivery `json:"delivery"`
}

// DefaultInstanceSettings are the settings of a new instance.
func DefaultInstanceSettings() InstanceSettings {
	return InstanceSettings{Bridges: Bridges{Events: []string{}}, Ingest: Ingest{Apps: []string{}},
		Delivery: Delivery{WebhookConcurrencyPerApp: 4}}
}

// Validate checks the value rules of every instance setting.
func (st InstanceSettings) Validate() error {
	bad := func(msg string) error { return fmt.Errorf("%w: %s", ErrInvalidSetting, msg) }
	for _, p := range st.Bridges.Events {
		if !events.ValidPattern(p) {
			return bad("bridges.events: " + p + " is not an event type or a pattern such as message.*")
		}
	}
	for _, a := range st.Ingest.Apps {
		if _, err := uuid.Parse(a); err != nil {
			return bad("ingest.apps holds app IDs: " + a + " is not one")
		}
	}
	if st.Delivery.WebhookConcurrencyPerApp < 1 || st.Delivery.WebhookConcurrencyPerApp > 32 {
		return bad("delivery.webhook_concurrency_per_app must be 1 to 32")
	}
	return nil
}

// LoadInstanceSettings reads the instance settings and their revision. Keys that were never set take the defaults.
func LoadInstanceSettings(ctx context.Context) (InstanceSettings, int, error) {
	var raw []byte
	var rev int
	if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT settings, revision FROM instance_settings`).Scan(&raw, &rev); err != nil {
		return InstanceSettings{}, 0, fmt.Errorf("load instance settings: %w", err)
	}
	st := DefaultInstanceSettings()
	if err := json.Unmarshal(raw, &st); err != nil {
		return InstanceSettings{}, 0, fmt.Errorf("decode instance settings: %w", err)
	}
	return st, rev, nil
}

// UpdateInstanceSettings applies a partial change of top-level keys (bridges, ingest, delivery) in the instance
// transaction of ctx and records each changed key (REQ-CORE-007).
func UpdateInstanceSettings(ctx context.Context, patch map[string]json.RawMessage, actor string) (InstanceSettings, int, error) {
	st, rev, err := LoadInstanceSettings(ctx)
	if err != nil {
		return st, rev, err
	}
	cur := map[string]json.RawMessage{}
	b, _ := json.Marshal(st)
	_ = json.Unmarshal(b, &cur)
	var keys []string
	old := map[string]json.RawMessage{}
	for k, v := range patch {
		o, ok := cur[k]
		if !ok {
			return st, rev, fmt.Errorf("%w: %s", ErrUnknownSetting, k)
		}
		if bytes.Equal(compact(o), compact(v)) {
			continue
		}
		keys, old[k], cur[k] = append(keys, k), o, v
	}
	if len(keys) == 0 {
		return st, rev, nil
	}
	nb, _ := json.Marshal(cur)
	next := DefaultInstanceSettings()
	dec := json.NewDecoder(bytes.NewReader(nb))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&next); err != nil {
		return st, rev, fmt.Errorf("%w: %v", ErrInvalidSetting, err)
	}
	if next.Bridges.Events == nil {
		next.Bridges.Events = []string{}
	}
	if next.Ingest.Apps == nil {
		next.Ingest.Apps = []string{}
	}
	if err := next.Validate(); err != nil {
		return st, rev, err
	}
	rev++
	stored, _ := json.Marshal(next)
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE instance_settings SET settings = $1, revision = $2, updated_at = now()`,
		stored, rev); err != nil {
		return st, rev, fmt.Errorf("save instance settings: %w", err)
	}
	slices.SortFunc(keys, strings.Compare)
	for _, k := range keys {
		if err := recordChange(ctx, nil, k, db.JSON{Raw: old[k]}, db.JSON{Raw: cur[k]}, rev, actor); err != nil {
			return next, rev, err
		}
	}
	return next, rev, nil
}
