// Package config is configuration as code (§15.5): a parley.yaml file declares the settings, policy templates,
// channel types, webhooks and before-send hooks of one app. Plan shows what apply would change; apply makes the
// changes in one transaction through the same functions and rules as the API; export writes the current state.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/hooks"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/modrules"
)

// File is a parley.yaml file. Every list is optional: apply manages only what the file names and deletes nothing.
type File struct {
	Settings        map[string]json.RawMessage `json:"settings,omitempty" doc:"App settings by key; keys left out keep their value"`
	PolicyTemplates []PolicyTemplate           `json:"policy_templates,omitempty"`
	Blocklists      []FileBlocklist            `json:"blocklists,omitempty" doc:"Word and regex lists that channel types assign in config.blocklists"`
	ChannelTypes    []ChannelType              `json:"channel_types,omitempty"`
	Webhooks        []Webhook                  `json:"webhooks,omitempty"`
	Hooks           []Hook                     `json:"hooks,omitempty"`
	PushProviders   []PushProvider             `json:"push_providers,omitempty"`
	Email           *Email                     `json:"email,omitempty" doc:"The app's SMTP override; leave it out to use the instance settings"`
}

// PolicyTemplate declares a template by preset or by definition.
type PolicyTemplate struct {
	Name       string                 `json:"name"`
	Preset     string                 `json:"preset,omitempty" doc:"A preset of Appendix D.2; or give definition"`
	Definition *disclosure.Definition `json:"definition,omitempty"`
}

// FileBlocklist declares a blocklist by its name (§14).
type FileBlocklist struct {
	Name  string   `json:"name"`
	Mode  string   `json:"mode,omitempty" enum:"word,regex" doc:"Default word"`
	Words []string `json:"words"`
}

// ChannelType declares a channel type. config holds only the keys that differ from the defaults.
type ChannelType struct {
	Name           string          `json:"name"`
	PolicyTemplate string          `json:"policy_template,omitempty" doc:"The name of a policy template"`
	Record         bool            `json:"record,omitempty"`
	Config         json.RawMessage `json:"config,omitempty" doc:"Keys of the channel type config; others take the defaults"`
}

// Webhook declares a webhook by its URL. Its secret is made by Parley and shown once in the apply result.
type Webhook struct {
	URL        string   `json:"url"`
	Events     []string `json:"events,omitempty" doc:"Empty: every event"`
	Disclosure string   `json:"disclosure,omitempty" enum:"full,handles" doc:"Default full"`
	Status     string   `json:"status,omitempty" enum:"active,paused,disabled" doc:"Default active"`
}

// Hook declares the before-send hook of a channel type.
type Hook struct {
	ChannelType string `json:"channel_type"`
	URL         string `json:"url"`
	TimeoutMS   int    `json:"timeout_ms,omitempty" doc:"Default 1500"`
	FailureMode string `json:"failure_mode,omitempty" enum:"allow,reject" doc:"Default reject for record and policy types, else allow"`
	Enabled     *bool  `json:"enabled,omitempty" doc:"Default true"`
}

// Change is one item of a plan or an apply.
type Change struct {
	Kind   string   `json:"kind" enum:"settings,policy_template,blocklist,channel_type,webhook,hook,channel,push_provider,email"`
	Name   string   `json:"name"`
	Action string   `json:"action" enum:"create,update,upgrade"`
	Fields []string `json:"fields,omitempty" doc:"The fields that change"`
}

// Result is a plan or an apply.
type Result struct {
	Changes []Change          `json:"changes"`
	Secrets map[string]string `json:"secrets,omitempty" doc:"Secrets of new webhooks and hooks by URL or channel type; shown once"`
}

// Env is what apply needs from the app.
type Env struct {
	Keys  *apps.Keyring
	Apps  *apps.Service
	App   *apps.App
	Actor string
	// CheckSMTPHost refuses an SMTP host that the outbound guard refuses (SI-12).
	CheckSMTPHost func(context.Context, string) error
}

// ErrInvalid is a file that does not fit the rules.
var ErrInvalid = errors.New("invalid configuration")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// errPlan rolls back the transaction of a plan.
var errPlan = errors.New("plan only")

// IsPlan reports whether an error is the rollback of a plan.
func IsPlan(err error) bool { return errors.Is(err, errPlan) }

// Run applies the file in the app transaction of ctx. With plan it returns errPlan after the changes, so the
// caller's transaction rolls back and nothing is kept (use IsPlan).
func Run(ctx context.Context, env Env, f *File, plan bool) (*Result, error) {
	r := &Result{Changes: []Change{}, Secrets: map[string]string{}}
	appID := env.App.ID()
	if err := applySettings(ctx, env, f, r); err != nil {
		return nil, err
	}
	templates, err := applyTemplates(ctx, env, f, r)
	if err != nil {
		return nil, err
	}
	if err := applyBlocklists(ctx, env, f, r); err != nil {
		return nil, err
	}
	if err := applyTypes(ctx, env, f, templates, r); err != nil {
		return nil, err
	}
	if err := applyWebhooks(ctx, env, f, r); err != nil {
		return nil, err
	}
	if err := applyHooks(ctx, env, f, r); err != nil {
		return nil, err
	}
	if err := applyPushProviders(ctx, env, f, r); err != nil {
		return nil, err
	}
	if err := applyEmail(ctx, env, f, r); err != nil {
		return nil, err
	}
	if len(r.Changes) > 0 && !plan {
		if err := audit.App(ctx, appID, env.Actor, "config.applied", "parley.yaml", map[string]any{"changes": r.Changes}); err != nil {
			return nil, err
		}
	}
	if len(r.Secrets) == 0 {
		r.Secrets = nil
	}
	if plan {
		r.Secrets = nil
		return r, errPlan
	}
	return r, nil
}

func applySettings(ctx context.Context, env Env, f *File, r *Result) error {
	if len(f.Settings) == 0 {
		return nil
	}
	cur := map[string]json.RawMessage{}
	b, _ := json.Marshal(env.App.Settings)
	_ = json.Unmarshal(b, &cur)
	var fields []string
	for k, v := range f.Settings {
		old, ok := cur[k]
		if !ok {
			return invalid("settings: %s is not an app setting", k)
		}
		if !jsonEqual(old, v) {
			fields = append(fields, k)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	sort.Strings(fields)
	if _, err := env.Apps.UpdateSettings(ctx, env.App.ID(), f.Settings, env.Actor); err != nil {
		return err
	}
	r.Changes = append(r.Changes, Change{Kind: "settings", Name: "settings", Action: "update", Fields: fields})
	return nil
}

func (t PolicyTemplate) definition() (*disclosure.Definition, error) {
	switch {
	case t.Preset != "" && t.Definition != nil:
		return nil, invalid("policy template %s: give preset or definition, not both", t.Name)
	case t.Preset != "":
		d := disclosure.Preset(t.Preset)
		if d == nil {
			return nil, invalid("policy template %s: preset %q is not known", t.Name, t.Preset)
		}
		return d, nil
	case t.Definition != nil:
		return t.Definition, nil
	}
	return nil, invalid("policy template %s: give preset or definition", t.Name)
}

// applyTemplates creates templates, or adds a version when the definition changed, and upgrades every live channel
// of the types that use the template; an upgrade that would lower disclosure refuses the whole apply.
func applyTemplates(ctx context.Context, env Env, f *File, r *Result) (map[string]uuid.UUID, error) {
	appID := env.App.ID()
	out := map[string]uuid.UUID{}
	all, err := disclosure.ListTemplates(ctx, appID)
	if err != nil {
		return nil, err
	}
	for _, t := range all {
		out[t.Name] = t.ID().ID
	}
	seen := map[string]bool{}
	for _, t := range f.PolicyTemplates {
		if seen[t.Name] {
			return nil, invalid("policy template %s is declared twice", t.Name)
		}
		seen[t.Name] = true
		d, err := t.definition()
		if err != nil {
			return nil, err
		}
		id, ok := out[t.Name]
		if !ok {
			tv, err := disclosure.CreateTemplate(ctx, appID, t.Name, d, env.Actor)
			if err != nil {
				return nil, err
			}
			out[t.Name] = tv.Template.ID().ID
			r.Changes = append(r.Changes, Change{Kind: "policy_template", Name: t.Name, Action: "create"})
			continue
		}
		tpl, err := disclosure.GetTemplate(ctx, appID, id)
		if err != nil {
			return nil, err
		}
		latest, err := disclosure.GetVersion(ctx, appID, id, tpl.LatestVersion)
		if err != nil {
			return nil, err
		}
		if definitionsEqual(latest.Definition, d) {
			continue
		}
		tv, err := disclosure.AddVersion(ctx, appID, id, d, env.Actor)
		if err != nil {
			return nil, err
		}
		r.Changes = append(r.Changes, Change{Kind: "policy_template", Name: t.Name, Action: "update",
			Fields: []string{fmt.Sprintf("version %d", tv.Version.ID().Version)}})
		types, err := channeltypes.List(ctx, appID)
		if err != nil {
			return nil, err
		}
		for _, ct := range types {
			if ct.PolicyTemplateID == nil || *ct.PolicyTemplateID != id {
				continue
			}
			cids, err := channels.OfType(ctx, appID, ct.ID().Name)
			if err != nil {
				return nil, err
			}
			for _, cid := range cids {
				if _, err := channels.UpgradePolicy(ctx, env.Keys, appID, ids.CID(cid), id, tv.Version.ID().Version, env.Actor); err != nil {
					var dec *channels.DecreaseError
					if errors.As(err, &dec) {
						dec.Summary = fmt.Sprintf("policy template %s: the new version would lower disclosure in the live channel %s", t.Name, cid)
					}
					return nil, err
				}
				r.Changes = append(r.Changes, Change{Kind: "channel", Name: cid, Action: "upgrade",
					Fields: []string{fmt.Sprintf("policy version %d", tv.Version.ID().Version)}})
			}
		}
	}
	return out, nil
}

// typeConfig merges the declared keys over the defaults of the type.
func typeConfig(raw json.RawMessage, policy bool) (channeltypes.Config, error) {
	base := channeltypes.DefaultConfig()
	if policy {
		base = channeltypes.DefaultPolicyConfig()
	}
	if len(raw) == 0 || string(raw) == "null" {
		return base, nil
	}
	b, _ := json.Marshal(base)
	var merged map[string]any
	_ = json.Unmarshal(b, &merged)
	var over map[string]any
	if err := json.Unmarshal(raw, &over); err != nil {
		return base, invalid("config is not an object")
	}
	if err := mergeInto(merged, over); err != nil {
		return base, err
	}
	nb, _ := json.Marshal(merged)
	var cfg channeltypes.Config
	dec := json.NewDecoder(bytes.NewReader(nb))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return base, invalid("config: %v", err)
	}
	return cfg, nil
}

// mergeInto overlays objects key by key; other values replace.
func mergeInto(dst, src map[string]any) error {
	for k, v := range src {
		cur, ok := dst[k]
		if !ok {
			return invalid("config: %s is not a channel type setting", k)
		}
		if sub, ok := v.(map[string]any); ok {
			if dsub, ok := cur.(map[string]any); ok && k != "grants" {
				if err := mergeInto(dsub, sub); err != nil {
					return err
				}
				continue
			}
		}
		dst[k] = v
	}
	return nil
}

func applyTypes(ctx context.Context, env Env, f *File, templates map[string]uuid.UUID, r *Result) error {
	appID := env.App.ID()
	seen := map[string]bool{}
	for _, t := range f.ChannelTypes {
		if seen[t.Name] {
			return invalid("channel type %s is declared twice", t.Name)
		}
		seen[t.Name] = true
		var tpl *uuid.UUID
		if t.PolicyTemplate != "" {
			id, ok := templates[t.PolicyTemplate]
			if !ok {
				return invalid("channel type %s: policy template %s does not exist", t.Name, t.PolicyTemplate)
			}
			tpl = &id
		}
		cfg, err := typeConfig(t.Config, tpl != nil)
		if err != nil {
			return fmt.Errorf("channel type %s: %w", t.Name, err)
		}
		if err := modrules.CheckRefs(ctx, cfg.Blocklists); err != nil {
			return fmt.Errorf("channel type %s: %w", t.Name, err)
		}
		ct, err := channeltypes.Get(ctx, appID, t.Name)
		if errors.Is(err, channeltypes.ErrNotFound) {
			if _, err := channeltypes.Create(ctx, appID, channeltypes.Input{Name: t.Name, Config: cfg, PolicyTemplateID: tpl, Record: t.Record}); err != nil {
				return err
			}
			if err := audit.App(ctx, appID, env.Actor, "channel_type.created", t.Name, map[string]any{"record": t.Record, "via": "config"}); err != nil {
				return err
			}
			r.Changes = append(r.Changes, Change{Kind: "channel_type", Name: t.Name, Action: "create"})
			continue
		}
		if err != nil {
			return err
		}
		if ct.Record != t.Record {
			return invalid("channel type %s: record cannot change after creation", t.Name)
		}
		if !reflect.DeepEqual(ct.PolicyTemplateID, tpl) {
			return invalid("channel type %s: the policy template cannot change after creation", t.Name)
		}
		fields := diffFields(ct.Config, cfg)
		if len(fields) == 0 {
			continue
		}
		if _, err := channeltypes.Update(ctx, appID, t.Name, cfg); err != nil {
			return err
		}
		if err := audit.App(ctx, appID, env.Actor, "channel_type.updated", t.Name, map[string]any{"fields": fields, "via": "config"}); err != nil {
			return err
		}
		r.Changes = append(r.Changes, Change{Kind: "channel_type", Name: t.Name, Action: "update", Fields: fields})
	}
	return nil
}

func applyBlocklists(ctx context.Context, env Env, f *File, r *Result) error {
	seen := map[string]bool{}
	for _, b := range f.Blocklists {
		if seen[b.Name] {
			return invalid("blocklist %s is declared twice", b.Name)
		}
		seen[b.Name] = true
		words := b.Words
		if words == nil {
			words = []string{}
		}
		mode := orDefault(b.Mode, modrules.ModeWord)
		cur, err := modrules.GetBlocklist(ctx, b.Name)
		if err != nil && !errors.Is(err, modrules.ErrBlocklistNotFound) {
			return err
		}
		if cur != nil && cur.Mode == mode && slices.Equal(cur.Words, words) {
			continue
		}
		if _, _, err := modrules.PutBlocklist(ctx, env.App.ID(), env.Actor, modrules.Blocklist{Name: b.Name, Mode: mode, Words: words}); err != nil {
			return fmt.Errorf("blocklist %s: %w", b.Name, err)
		}
		c := Change{Kind: "blocklist", Name: b.Name, Action: "create"}
		if cur != nil {
			c.Action = "update"
			if cur.Mode != mode {
				c.Fields = append(c.Fields, "mode")
			}
			if !slices.Equal(cur.Words, words) {
				c.Fields = append(c.Fields, "words")
			}
		}
		r.Changes = append(r.Changes, c)
	}
	return nil
}

func applyWebhooks(ctx context.Context, env Env, f *File, r *Result) error {
	appID := env.App.ID()
	list, err := delivery.ListWebhooks(ctx, appID)
	if err != nil {
		return err
	}
	byURL := map[string]*delivery.Webhook{}
	for _, w := range list {
		byURL[w.URL] = w
	}
	seen := map[string]bool{}
	for _, w := range f.Webhooks {
		if seen[w.URL] {
			return invalid("webhook %s is declared twice", w.URL)
		}
		seen[w.URL] = true
		events := w.Events
		if events == nil {
			events = []string{}
		}
		disc, status := orDefault(w.Disclosure, delivery.DisclosureFull), orDefault(w.Status, delivery.StatusActive)
		cur, ok := byURL[w.URL]
		if !ok {
			url := w.URL
			created, secret, err := delivery.CreateWebhook(ctx, env.Keys, appID, delivery.WebhookInput{URL: &url, Events: events, Disclosure: &disc}, env.Actor)
			if err != nil {
				return err
			}
			if status != delivery.StatusActive {
				if _, err := delivery.UpdateWebhook(ctx, appID, created.ID(), delivery.WebhookInput{Status: &status}, env.Actor); err != nil {
					return err
				}
			}
			r.Secrets[w.URL] = secret
			r.Changes = append(r.Changes, Change{Kind: "webhook", Name: w.URL, Action: "create"})
			continue
		}
		var fields []string
		in := delivery.WebhookInput{}
		if !slices.Equal(cur.Events, events) {
			fields, in.Events = append(fields, "events"), events
		}
		if cur.Disclosure != disc {
			fields, in.Disclosure = append(fields, "disclosure"), &disc
		}
		if cur.Status != status {
			fields, in.Status = append(fields, "status"), &status
		}
		if len(fields) == 0 {
			continue
		}
		if _, err := delivery.UpdateWebhook(ctx, appID, cur.ID(), in, env.Actor); err != nil {
			return err
		}
		r.Changes = append(r.Changes, Change{Kind: "webhook", Name: w.URL, Action: "update", Fields: fields})
	}
	return nil
}

func applyHooks(ctx context.Context, env Env, f *File, r *Result) error {
	appID := env.App.ID()
	seen := map[string]bool{}
	for _, h := range f.Hooks {
		if seen[h.ChannelType] {
			return invalid("the hook of %s is declared twice", h.ChannelType)
		}
		seen[h.ChannelType] = true
		ct, err := channeltypes.Get(ctx, appID, h.ChannelType)
		if err != nil {
			return fmt.Errorf("hook of %s: %w", h.ChannelType, err)
		}
		strict := ct.Record || ct.PolicyTemplateID != nil
		want := hookWant(h, strict)
		cur, err := hooks.Get(ctx, appID, h.ChannelType)
		if err != nil && !errors.Is(err, hooks.ErrNotFound) {
			return err
		}
		in := hooks.Input{}
		var fields []string
		if cur == nil || cur.URL != want.URL {
			fields, in.URL = append(fields, "url"), &want.URL
		}
		if cur == nil || cur.TimeoutMS != want.TimeoutMS {
			fields, in.TimeoutMS = append(fields, "timeout_ms"), &want.TimeoutMS
		}
		if cur == nil || cur.FailureMode != want.FailureMode {
			fields, in.FailureMode = append(fields, "failure_mode"), &want.FailureMode
		}
		if cur == nil || cur.Enabled != *want.Enabled {
			fields, in.Enabled = append(fields, "enabled"), want.Enabled
		}
		if len(fields) == 0 {
			continue
		}
		_, secret, err := hooks.Put(ctx, env.Keys, appID, h.ChannelType, strict, in, env.Actor)
		if err != nil {
			return err
		}
		action := "update"
		if cur == nil {
			action, fields = "create", nil
			r.Secrets["hook:"+h.ChannelType] = secret
		}
		r.Changes = append(r.Changes, Change{Kind: "hook", Name: h.ChannelType, Action: action, Fields: fields})
	}
	return nil
}

func hookWant(h Hook, strict bool) Hook {
	if h.TimeoutMS == 0 {
		h.TimeoutMS = int(hooks.DefaultTimeout.Milliseconds())
	}
	if h.FailureMode == "" {
		h.FailureMode = hooks.FailAllow
		if strict {
			h.FailureMode = hooks.FailReject
		}
	}
	if h.Enabled == nil {
		on := true
		h.Enabled = &on
	}
	return h
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(x, y)
}

func definitionsEqual(a, b *disclosure.Definition) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return jsonEqual(x, y)
}

// diffFields lists the top-level config keys that differ.
func diffFields(a, b channeltypes.Config) []string {
	var x, y map[string]json.RawMessage
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	_ = json.Unmarshal(ab, &x)
	_ = json.Unmarshal(bb, &y)
	var out []string
	for k, v := range y {
		if !jsonEqual(x[k], v) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
