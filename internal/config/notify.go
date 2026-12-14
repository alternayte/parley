package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/users"
)

// PushProvider declares a push provider by kind and name. Credentials are write only: an export leaves them out,
// and an apply without them keeps the stored ones. A file can name an environment variable as ${NAME}; the CLI
// puts in its value.
type PushProvider struct {
	Kind        string `json:"kind" enum:"apns,fcm,webpush"`
	Name        string `json:"name,omitempty" doc:"Default default"`
	KeyP8       string `json:"key_p8,omitempty" doc:"APNs: the .p8 key; required at create"`
	KeyID       string `json:"key_id,omitempty"`
	TeamID      string `json:"team_id,omitempty"`
	BundleID    string `json:"bundle_id,omitempty"`
	Environment string `json:"environment,omitempty" enum:"sandbox,production" doc:"APNs; default production"`
	// ServiceAccount is the JSON key file of FCM as text; required at create.
	ServiceAccount string `json:"service_account,omitempty" doc:"FCM: the service account JSON key file as text"`
	Subject        string `json:"subject,omitempty" doc:"Web Push: a mailto: or https: URL"`
}

// Email declares the app's SMTP override. The password is write only, as for push credentials.
type Email struct {
	Host           string `json:"host"`
	Port           int    `json:"port,omitempty" doc:"Default by tls: 587, 465 or 25"`
	Username       string `json:"username,omitempty"`
	Password       string `json:"password,omitempty"`
	TLS            string `json:"tls,omitempty" enum:"starttls,tls,none" doc:"Default starttls"`
	From           string `json:"from"`
	DigestDelayMin int    `json:"digest_delay_min,omitempty" doc:"Default 30"`
}

func applyPushProviders(ctx context.Context, env Env, f *File, r *Result) error {
	appID := env.App.ID()
	list, err := delivery.ListProviders(ctx, appID)
	if err != nil {
		return err
	}
	have := map[string]*delivery.Provider{}
	for _, p := range list {
		have[p.Kind+"/"+p.Name] = p
	}
	seen := map[string]bool{}
	for _, d := range f.PushProviders {
		name := orDefault(d.Name, "default")
		key := d.Kind + "/" + name
		if seen[key] {
			return invalid("push provider %s is declared twice", key)
		}
		seen[key] = true
		in := delivery.ProviderInput{Name: &name}
		set := func(field string, v string, cur string, dst **string, fields *[]string) {
			if v != "" && v != cur {
				*dst, *fields = &v, append(*fields, field)
			}
		}
		cur := have[key]
		info := delivery.ProviderInfo{}
		var secrets delivery.ProviderSecrets
		if cur != nil {
			info = cur.Info
			if secrets, err = cur.Secrets(ctx, env.Keys); err != nil {
				return err
			}
		}
		var fields []string
		switch d.Kind {
		case users.DeviceAPNs:
			set("key_p8", d.KeyP8, secrets.APNs.KeyP8, &in.KeyP8, &fields)
			set("key_id", d.KeyID, info.KeyID, &in.KeyID, &fields)
			set("team_id", d.TeamID, info.TeamID, &in.TeamID, &fields)
			set("bundle_id", d.BundleID, info.BundleID, &in.BundleID, &fields)
			set("environment", orDefault(d.Environment, "production"), info.Environment, &in.Environment, &fields)
		case users.DeviceFCM:
			if d.ServiceAccount != "" && !jsonSame([]byte(d.ServiceAccount), secrets.FCM.ServiceAccount) {
				in.ServiceAccount, fields = json.RawMessage(d.ServiceAccount), append(fields, "service_account")
			}
		case users.DeviceWebPush:
			set("subject", d.Subject, info.Subject, &in.Subject, &fields)
		default:
			return invalid("push provider %s: kind must be apns, fcm or webpush", key)
		}
		if cur == nil {
			if _, err := delivery.CreateProvider(ctx, env.Keys, appID, d.Kind, in, env.Actor); err != nil {
				return err
			}
			r.Changes = append(r.Changes, Change{Kind: "push_provider", Name: key, Action: "create"})
			continue
		}
		if len(fields) == 0 {
			continue
		}
		if _, err := delivery.UpdateProvider(ctx, env.Keys, appID, cur.ID, in, env.Actor); err != nil {
			return err
		}
		r.Changes = append(r.Changes, Change{Kind: "push_provider", Name: key, Action: "update", Fields: fields})
	}
	return nil
}

// jsonSame reports whether two JSON documents hold the same value.
func jsonSame(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return bytes.Equal(xa, ya)
}

func applyEmail(ctx context.Context, env Env, f *File, r *Result) error {
	if f.Email == nil {
		return nil
	}
	appID := env.App.ID()
	d := f.Email
	cur, err := delivery.GetEmail(ctx, env.Keys, &appID)
	created := errors.Is(err, delivery.ErrEmailNotSet)
	if created {
		cur, err = &delivery.EmailSettings{}, nil
	}
	if err != nil {
		return err
	}
	in := delivery.EmailInput{}
	var fields []string
	str := func(field, v, have string, dst **string) {
		if v != have {
			*dst, fields = &v, append(fields, field)
		}
	}
	num := func(field string, v, have int, dst **int) {
		if v != have {
			*dst, fields = &v, append(fields, field)
		}
	}
	tls := orDefault(d.TLS, delivery.TLSStartTLS)
	port := d.Port
	if port == 0 {
		port = map[string]int{delivery.TLSStartTLS: 587, delivery.TLSImplicit: 465, delivery.TLSNone: 25}[tls]
	}
	delay := d.DigestDelayMin
	if delay == 0 {
		delay = delivery.DefaultDigestDelay
	}
	str("host", d.Host, cur.SMTP.Host, &in.Host)
	num("port", port, cur.SMTP.Port, &in.Port)
	str("username", d.Username, cur.SMTP.Username, &in.Username)
	str("tls", tls, cur.SMTP.TLS, &in.TLS)
	str("from", d.From, cur.From, &in.From)
	num("digest_delay_min", delay, cur.DigestDelayMin, &in.DigestDelayMin)
	if d.Password != "" && d.Password != cur.SMTP.Password {
		in.Password, fields = &d.Password, append(fields, "password")
	}
	if len(fields) == 0 {
		return nil
	}
	if _, err := delivery.PutEmail(ctx, env.Keys, &appID, in, env.CheckSMTPHost, env.Actor); err != nil {
		return err
	}
	action := "update"
	if created {
		action, fields = "create", nil
	}
	r.Changes = append(r.Changes, Change{Kind: "email", Name: "smtp", Action: action, Fields: fields})
	return nil
}

// exportPush adds the push providers of an app, without their credentials.
func exportPush(ctx context.Context, appID uuid.UUID, f *File) error {
	list, err := delivery.ListProviders(ctx, appID)
	if err != nil {
		return err
	}
	for _, p := range list {
		x := PushProvider{Kind: p.Kind}
		if p.Name != "default" {
			x.Name = p.Name
		}
		switch p.Kind {
		case users.DeviceAPNs:
			x.KeyID, x.TeamID, x.BundleID = p.Info.KeyID, p.Info.TeamID, p.Info.BundleID
			if p.Info.Environment != "production" {
				x.Environment = p.Info.Environment
			}
		case users.DeviceWebPush:
			x.Subject = p.Info.Subject
		}
		f.PushProviders = append(f.PushProviders, x)
	}
	sort.Slice(f.PushProviders, func(i, j int) bool {
		a, b := f.PushProviders[i], f.PushProviders[j]
		return a.Kind+"/"+a.Name < b.Kind+"/"+b.Name
	})
	return nil
}

// exportEmail adds the SMTP override of an app, without its password.
func exportEmail(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, f *File) error {
	e, err := delivery.GetEmail(ctx, keys, &appID)
	if errors.Is(err, delivery.ErrEmailNotSet) {
		return nil
	}
	if err != nil {
		return err
	}
	x := &Email{Host: e.SMTP.Host, Username: e.SMTP.Username, From: e.From}
	if e.SMTP.TLS != delivery.TLSStartTLS {
		x.TLS = e.SMTP.TLS
	}
	if def := map[string]int{delivery.TLSStartTLS: 587, delivery.TLSImplicit: 465, delivery.TLSNone: 25}[e.SMTP.TLS]; e.SMTP.Port != def {
		x.Port = e.SMTP.Port
	}
	if e.DigestDelayMin != delivery.DefaultDigestDelay {
		x.DigestDelayMin = e.DigestDelayMin
	}
	f.Email = x
	return nil
}
