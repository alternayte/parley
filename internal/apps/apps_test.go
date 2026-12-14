package apps_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/hooks"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/testkit"
	"github.com/alternayte/parley/internal/users"
)

func newService(t *testing.T) (*apps.Service, *dbtest.Database, []byte) {
	t.Helper()
	d := dbtest.New(t)
	master, _ := apps.NewKey()
	kr, err := apps.NewKeyring(master)
	if err != nil {
		t.Fatal(err)
	}
	return &apps.Service{DB: d.Open(t), Keys: kr}, d, master
}

func TestSCN_CORE_010_SecretsEncryptedAndMasterRotation(t *testing.T) {
	ctx := context.Background()
	svc, d, master := newService(t)
	testkit.SecretBytes("master key", master)

	// The log capture works: a line through the default logger reaches it. TestMain checks it for secrets.
	slog.Info("log capture canary", "value", "cnry-capture-4b1d")
	if !testkit.Captured("cnry-capture-4b1d") {
		t.Fatal("the default logger does not write to the test log capture")
	}

	created, err := svc.Create(ctx, "acme", "admin@test")
	if err != nil {
		t.Fatal(err)
	}
	appID := created.App.ID()
	second, _, err := svc.AddSecret(ctx, appID, "admin@test")
	if err != nil {
		t.Fatal(err)
	}
	plain := []string{created.Secret, second}
	for _, p := range plain {
		testkit.Secret("app secret", p)
	}
	// Webhook and hook secrets (S5) go through the same app data key.
	var hook *delivery.Webhook
	var beforeSend *hooks.Hook
	var provider *delivery.Provider
	err = svc.DB.InApp(ctx, appID, func(ctx context.Context) error {
		u := "https://hooks.acme.test/in"
		w, ws, err := delivery.CreateWebhook(ctx, svc.Keys, appID, delivery.WebhookInput{URL: &u}, "admin@test")
		if err != nil {
			return err
		}
		h, hs, err := hooks.Put(ctx, svc.Keys, appID, "messaging", false, hooks.Input{URL: &u}, "admin@test")
		if err != nil {
			return err
		}
		hook, beforeSend = w, h
		plain = append(plain, ws, hs)
		testkit.Secret("webhook secret", ws)
		testkit.Secret("hook secret", hs)
		// Push credentials and device tokens (S6).
		subject := "mailto:push@acme.test"
		if provider, err = delivery.CreateProvider(ctx, svc.Keys, appID, users.DeviceWebPush, delivery.ProviderInput{Subject: &subject}, "admin@test"); err != nil {
			return err
		}
		ps, err := provider.Secrets(ctx, svc.Keys)
		if err != nil {
			return err
		}
		name := "U"
		if _, err := users.Upsert(ctx, appID, []users.Input{{ID: "u1", Name: &name}}); err != nil {
			return err
		}
		device := "cnry-device-token-7f3a"
		if _, err := users.RegisterDevice(ctx, svc.Keys, appID, "u1", users.DeviceFCM, device, ""); err != nil {
			return err
		}
		smtpPass := "cnry-smtp-pass-41c9"
		host, from, user := "smtp.acme.test", "chat@acme.test", "mailer"
		if _, err := delivery.PutEmail(ctx, svc.Keys, &appID, delivery.EmailInput{Host: &host, From: &from, Username: &user, Password: &smtpPass}, nil, "admin@test"); err != nil {
			return err
		}
		testkit.Secret("smtp password", smtpPass)
		plain = append(plain, ps.WebPush.PrivateKey, device, smtpPass)
		testkit.Secret("vapid private key", ps.WebPush.PrivateKey)
		testkit.Secret("device token", device)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The database holds only ciphertext: no column of any row holds a secret.
	admin := dbtest.Conn(t, d.AdminDSN)
	for _, table := range []string{"app_secrets", "data_keys", "apps", "settings_history", "webhooks", "hooks", "audit_log",
		"push_providers", "devices", "email_settings"} {
		var dump string
		if err := admin.QueryRow(ctx, `SELECT coalesce(string_agg(t::text, ' '), '') FROM parley.`+table+` t`).Scan(&dump); err != nil {
			t.Fatal(err)
		}
		for _, p := range plain {
			if strings.Contains(dump, p) {
				t.Fatalf("table %s holds a secret in plain text", table)
			}
		}
	}

	// Responses show only last4.
	var infos []apps.SecretInfo
	err = svc.DB.InApp(ctx, appID, func(ctx context.Context) error {
		var err error
		infos, err = apps.Secrets(ctx, appID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(infos)
	for _, p := range plain {
		if bytes.Contains(b, []byte(p)) {
			t.Fatal("secret list holds a secret")
		}
	}
	if len(infos) != 2 || infos[0].Last4 != created.Secret[len(created.Secret)-4:] {
		t.Fatalf("secret list = %+v", infos)
	}
	if _, _, err := svc.AddSecret(ctx, appID, "admin@test"); err == nil {
		t.Fatal("a third active secret was accepted")
	}

	// Master rotation: all secrets still decrypt with the new key; the old key no longer opens the data keys.
	newMaster, _ := apps.NewKey()
	testkit.SecretBytes("master key", newMaster)
	n, err := apps.RotateMaster(ctx, svc.DB, master, newMaster)
	if err != nil || n < 1 {
		t.Fatalf("rotate: n=%d err=%v", n, err)
	}
	if again, err := apps.RotateMaster(ctx, svc.DB, master, newMaster); err != nil || again != 0 {
		t.Fatalf("second rotate changed %d keys: %v", again, err)
	}
	newKR, _ := apps.NewKeyring(newMaster)
	fresh := &apps.Service{DB: svc.DB, Keys: newKR}
	var got [][]byte
	err = svc.DB.InApp(ctx, appID, func(ctx context.Context) error {
		var err error
		got, err = fresh.ActiveSecrets(ctx, appID)
		return err
	})
	if err != nil || len(got) != 2 || string(got[0]) != created.Secret || string(got[1]) != second {
		t.Fatalf("secrets after rotation: %v", err)
	}
	err = svc.DB.InApp(ctx, appID, func(ctx context.Context) error {
		ws, err := delivery.Secret(ctx, newKR, hook)
		if err != nil || string(ws) != plain[2] {
			return fmt.Errorf("the webhook secret after rotation: %v", err)
		}
		p, err := delivery.GetProvider(ctx, appID, provider.ID)
		if err != nil {
			return err
		}
		if ps, err := p.Secrets(ctx, newKR); err != nil || ps.WebPush.PrivateKey != plain[4] {
			return fmt.Errorf("the push credentials after rotation: %v", err)
		}
		if ds, err := users.Devices(ctx, newKR, appID, "u1"); err != nil || len(ds) != 1 || ds[0].Token != plain[5] {
			return fmt.Errorf("the device token after rotation: %v", err)
		}
		if es, err := delivery.GetEmail(ctx, newKR, &appID); err != nil || es.SMTP.Password != plain[6] {
			return fmt.Errorf("the SMTP password after rotation: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if beforeSend.SecretLast4 != plain[3][len(plain[3])-4:] {
		t.Fatal("the hook shows another last4")
	}
	oldKR, _ := apps.NewKeyring(master)
	err = svc.DB.InApp(ctx, appID, func(ctx context.Context) error {
		_, err := oldKR.DataKey(ctx, appID)
		return err
	})
	if err == nil {
		t.Fatal("the old master key still opens the data key")
	}
}

func TestSCN_CORE_007_SettingsHistory(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newService(t)
	created, err := svc.Create(ctx, "acme", "root@test")
	if err != nil {
		t.Fatal(err)
	}
	id := created.App.ID()
	if _, err := svc.UpdateSettings(ctx, id, map[string]json.RawMessage{"allowed_origins": json.RawMessage(`["http://localhost:5173"]`)}, "ana-admin@test"); err != nil {
		t.Fatal(err)
	}
	a, err := svc.UpdateSettings(ctx, id, map[string]json.RawMessage{"allowed_origins": json.RawMessage(`["http://localhost:5173","https://app.test"]`)}, "ben-admin@test")
	if err != nil {
		t.Fatal(err)
	}
	if a.SettingsRevision != 3 {
		t.Fatalf("revision = %d, want 3", a.SettingsRevision)
	}
	var hist []*apps.SettingChange
	_ = svc.DB.InApp(ctx, id, func(ctx context.Context) error {
		var err error
		hist, err = apps.History(ctx, id, 10)
		return err
	})
	var origins []*apps.SettingChange
	for _, h := range hist {
		if h.Key == "allowed_origins" {
			origins = append(origins, h)
		}
	}
	if len(origins) != 2 {
		t.Fatalf("history rows = %d, want 2", len(origins))
	}
	newest, oldest := origins[0], origins[1]
	if newest.ChangedBy != "ben-admin@test" || newest.Revision != 3 || oldest.ChangedBy != "ana-admin@test" || oldest.Revision != 2 {
		t.Fatalf("history authors/revisions: %+v %+v", newest, oldest)
	}
	if string(oldest.Old.Raw) != `[]` || string(newest.Old.Raw) != `["http://localhost:5173"]` ||
		!strings.Contains(string(newest.New.Raw), "https://app.test") || newest.CreatedAt().IsZero() {
		t.Fatalf("history values: old=%s new=%s", newest.Old.Raw, newest.New.Raw)
	}
	if _, err := svc.UpdateSettings(ctx, id, map[string]json.RawMessage{"no_such": json.RawMessage(`1`)}, "x"); err == nil {
		t.Fatal("unknown setting accepted")
	}
	if _, err := svc.UpdateSettings(ctx, id, map[string]json.RawMessage{"allowed_origins": json.RawMessage(`["evil"]`)}, "x"); err == nil {
		t.Fatal("bad origin accepted")
	}
}

func TestSecretRevokeRules(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newService(t)
	created, err := svc.Create(ctx, "acme", "x")
	if err != nil {
		t.Fatal(err)
	}
	id := created.App.ID()
	var infos []apps.SecretInfo
	_ = svc.DB.InApp(ctx, id, func(ctx context.Context) error {
		var err error
		infos, err = apps.Secrets(ctx, id)
		return err
	})
	if err := svc.RevokeSecret(ctx, id, infos[0].ID, "x"); err == nil {
		t.Fatal("revoked the last active secret")
	}
	if err := svc.RevokeSecret(ctx, id, uuid.New(), "x"); err == nil {
		t.Fatal("revoked an unknown secret")
	}
	_ = drel.ErrNotFound
}
