package config

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/hooks"
	"github.com/alternayte/parley/internal/modrules"
)

// Export writes the current state of an app as a file. Values that equal their defaults are left out, so applying
// the export changes nothing and an export of that state is the same file.
func Export(ctx context.Context, keys *apps.Keyring, app *apps.App) (*File, error) {
	appID := app.ID()
	f := &File{}

	cur, def := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	b, _ := json.Marshal(app.Settings)
	_ = json.Unmarshal(b, &cur)
	b, _ = json.Marshal(apps.DefaultSettings())
	_ = json.Unmarshal(b, &def)
	for k, v := range cur {
		if !jsonEqual(v, def[k]) {
			if f.Settings == nil {
				f.Settings = map[string]json.RawMessage{}
			}
			f.Settings[k] = v
		}
	}

	templates, err := disclosure.ListTemplates(ctx, appID)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, t := range templates {
		names[t.ID().ID.String()] = t.Name
		tv, err := disclosure.GetVersion(ctx, appID, t.ID().ID, t.LatestVersion)
		if err != nil {
			return nil, err
		}
		pt := PolicyTemplate{Name: t.Name, Definition: tv.Definition}
		for _, p := range disclosure.PresetNames {
			if definitionsEqual(disclosure.Preset(p), tv.Definition) {
				pt = PolicyTemplate{Name: t.Name, Preset: p}
				break
			}
		}
		f.PolicyTemplates = append(f.PolicyTemplates, pt)
	}
	sort.Slice(f.PolicyTemplates, func(i, j int) bool { return f.PolicyTemplates[i].Name < f.PolicyTemplates[j].Name })

	lists, err := modrules.ListBlocklists(ctx)
	if err != nil {
		return nil, err
	}
	for _, b := range lists {
		x := FileBlocklist{Name: b.Name, Words: b.Words}
		if b.Mode != modrules.ModeWord {
			x.Mode = b.Mode
		}
		f.Blocklists = append(f.Blocklists, x)
	}

	types, err := channeltypes.List(ctx, appID)
	if err != nil {
		return nil, err
	}
	for _, ct := range types {
		x := ChannelType{Name: ct.ID().Name, Record: ct.Record}
		base := channeltypes.DefaultConfig()
		if ct.PolicyTemplateID != nil {
			x.PolicyTemplate = names[ct.PolicyTemplateID.String()]
			base = channeltypes.DefaultPolicyConfig()
		}
		var have, want map[string]json.RawMessage
		hb, _ := json.Marshal(ct.Config)
		bb, _ := json.Marshal(base)
		_ = json.Unmarshal(hb, &have)
		_ = json.Unmarshal(bb, &want)
		diff := map[string]json.RawMessage{}
		for k, v := range have {
			if !jsonEqual(v, want[k]) {
				diff[k] = v
			}
		}
		if len(diff) > 0 {
			x.Config, _ = json.Marshal(diff)
		}
		f.ChannelTypes = append(f.ChannelTypes, x)

		h, err := hooks.Get(ctx, appID, ct.ID().Name)
		if errors.Is(err, hooks.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		strict := ct.Record || ct.PolicyTemplateID != nil
		d := hookWant(Hook{ChannelType: h.ChannelType, URL: h.URL}, strict)
		y := Hook{ChannelType: h.ChannelType, URL: h.URL}
		if h.TimeoutMS != d.TimeoutMS {
			y.TimeoutMS = h.TimeoutMS
		}
		if h.FailureMode != d.FailureMode {
			y.FailureMode = h.FailureMode
		}
		if !h.Enabled {
			off := false
			y.Enabled = &off
		}
		f.Hooks = append(f.Hooks, y)
	}

	webhooks, err := delivery.ListWebhooks(ctx, appID)
	if err != nil {
		return nil, err
	}
	for _, w := range webhooks {
		x := Webhook{URL: w.URL}
		if len(w.Events) > 0 {
			x.Events = w.Events
		}
		if w.Disclosure != delivery.DisclosureFull {
			x.Disclosure = w.Disclosure
		}
		if w.Status != delivery.StatusActive {
			x.Status = w.Status
		}
		f.Webhooks = append(f.Webhooks, x)
	}
	sort.Slice(f.Webhooks, func(i, j int) bool { return f.Webhooks[i].URL < f.Webhooks[j].URL })
	if err := exportPush(ctx, appID, f); err != nil {
		return nil, err
	}
	return f, exportEmail(ctx, keys, appID, f)
}
