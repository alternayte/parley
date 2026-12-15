package db_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"testing"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/hooks"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/moderation"
	"github.com/alternayte/parley/internal/modrules"
	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/privacy"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/records/export"
	"github.com/alternayte/parley/internal/testkit"
	"github.com/alternayte/parley/internal/usage"
	"github.com/alternayte/parley/internal/users"
)

type tableInfo struct {
	name     string
	rls      bool
	force    bool
	policies int
	hasAppID bool
}

func parleyTables(t *testing.T, conn *pgx.Conn) []tableInfo {
	t.Helper()
	rows, err := conn.Query(context.Background(), `
		SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity,
		       (SELECT count(*) FROM pg_policy p WHERE p.polrelid = c.oid)::int,
		       EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'app_id' AND NOT a.attisdropped)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'parley' AND c.relkind IN ('r', 'p') AND NOT c.relispartition ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []tableInfo
	for rows.Next() {
		var ti tableInfo
		if err := rows.Scan(&ti.name, &ti.rls, &ti.force, &ti.policies, &ti.hasAppID); err != nil {
			t.Fatal(err)
		}
		out = append(out, ti)
	}
	return out
}

func TestSCN_CORE_011_RowLevelSecurityIsolatesApps(t *testing.T) {
	f := testkit.NewFixture(t)
	ctx := context.Background()

	// Rows in acme, other and the instance, in every app table that S1 writes.
	for _, a := range []testkit.App{f.Acme, f.Other} {
		user := testkit.ID("ana")
		if a.ID() == f.Other.ID() {
			user = "mallory"
		}
		if _, err := f.Apps.UpdateSettings(ctx, a.ID(), map[string]json.RawMessage{"push_mode": json.RawMessage(`"off"`)}, "test"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.Apps.AddSecret(ctx, a.ID(), "test"); err != nil {
			t.Fatal(err)
		}
		f.InApp(t, a, func(ctx context.Context) error {
			c, err := channels.Create(ctx, f.Keys, a.ID(), channels.CreateInput{Type: "messaging", ID: "rls",
				Members: []channels.MemberInput{{UserID: user}}})
			if err != nil {
				return err
			}
			sent, err := messages.Send(ctx, f.Keys, a.ID(), messages.Caller{Server: true}, messages.SendInput{CID: c.Channel.CID(), UserID: user, Text: "x"})
			if err != nil {
				return err
			}
			if _, err := messages.AddReaction(ctx, f.Keys, a.ID(), messages.Caller{Server: true}, sent.Message.ID(),
				messages.ReactionInput{Type: "like", UserID: user}); err != nil {
				return err
			}
			name := "Contact"
			if _, err := users.Upsert(ctx, a.ID(), []users.Input{{ID: "rls-contact", Name: &name}}); err != nil {
				return err
			}
			if _, err = users.SetContacts(ctx, a.ID(), user, []ids.UserID{"rls-contact"}); err != nil {
				return err
			}
			if err := users.Block(ctx, a.ID(), user, "rls-contact"); err != nil {
				return err
			}
			if _, err := apps.ClaimIdempotency(ctx, a.ID(), "rls", "/v1/users", "h"); err != nil {
				return err
			}
			rec := &files.Received{MIME: "text/plain", Size: 1, SHA256: "00"}
			if _, err := files.Insert(ctx, files.SaveInput{AppID: a.ID(), CID: c.Channel.CID(), UserID: user, Name: "a.txt"}, uuid.New(), rec,
				files.ScrubNotNeeded); err != nil {
				return err
			}
			tpl, err := disclosure.CreateTemplate(ctx, a.ID(), "rls", disclosure.Preset("peer_review_double_blind"), "test")
			if err != nil {
				return err
			}
			id := tpl.Template.ID().ID
			if _, err := channeltypes.Create(ctx, a.ID(), channeltypes.Input{Name: "rls-review", Config: channeltypes.DefaultPolicyConfig(),
				PolicyTemplateID: &id}); err != nil {
				return err
			}
			if _, err := channels.Create(ctx, f.Keys, a.ID(), channels.CreateInput{Type: "rls-review", ID: "p",
				Members: []channels.MemberInput{{UserID: user, Party: "author"}}}); err != nil {
				return err
			}
			recCfg := channeltypes.DefaultPolicyConfig()
			recCfg.Features.Search = true
			if _, err := channeltypes.Create(ctx, a.ID(), channeltypes.Input{Name: "rls-record", Config: recCfg, Record: true,
				PolicyTemplateID: &id}); err != nil {
				return err
			}
			rc, err := channels.Create(ctx, f.Keys, a.ID(), channels.CreateInput{Type: "rls-record", ID: "r",
				Members: []channels.MemberInput{{UserID: user, Party: "author"}}})
			if err != nil {
				return err
			}
			if _, err := messages.Send(ctx, f.Keys, a.ID(), messages.Caller{Server: true}, messages.SendInput{CID: rc.Channel.CID(),
				UserID: user, Text: "record"}); err != nil {
				return err
			}
			if _, err := records.AnchorHead(ctx, a.ID(), string(rc.Channel.CID()), ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))); err != nil {
				return err
			}
			hookURL := "https://hooks.acme.test/x"
			if _, _, err := delivery.CreateWebhook(ctx, f.Keys, a.ID(), delivery.WebhookInput{URL: &hookURL}, "test"); err != nil {
				return err
			}
			if _, _, err := hooks.Put(ctx, f.Keys, a.ID(), "messaging", false, hooks.Input{URL: &hookURL}, "test"); err != nil {
				return err
			}
			if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO deliveries_log (app_id, delivery_id, kind, target, status, attempt)
				VALUES ($1, $2, 'webhook', 'webhook:x', 'delivered', 0)`, a.ID(), uuid.New()); err != nil {
				return err
			}
			if _, err := export.Create(ctx, f.Keys, a.ID(), rc.Channel, true, "", true, "server"); err != nil {
				return err
			}
			gone := "Gone"
			if _, err := users.Upsert(ctx, a.ID(), []users.Input{{ID: "rls-gone", Name: &gone}}); err != nil {
				return err
			}
			if _, _, err := privacy.DeleteUser(ctx, f.Keys, a.ID(), "rls-gone", privacy.ModeHard, "server"); err != nil {
				return err
			}
			if _, err := notifications.Create(ctx, a.ID(), notifications.Input{UserIDs: []ids.UserID{user}, Category: "rls", Title: "rls"}); err != nil {
				return err
			}
			if _, err := users.RegisterDevice(ctx, f.Keys, a.ID(), user, users.DeviceFCM, "rls-token", ""); err != nil {
				return err
			}
			subject := "mailto:rls@acme.test"
			if _, err := delivery.CreateProvider(ctx, f.Keys, a.ID(), users.DeviceWebPush, delivery.ProviderInput{Subject: &subject}, "test"); err != nil {
				return err
			}
			if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO push_state (app_id, user_id, cid, last_alert_at)
				VALUES ($1, $2, 'messaging:rls', now())`, a.ID(), string(user)); err != nil {
				return err
			}
			if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO digest_state (app_id, user_id, pending_since)
				VALUES ($1, $2, now())`, a.ID(), string(user)); err != nil {
				return err
			}
			host, from, appID := "smtp.acme.test", "chat@acme.test", a.ID()
			if _, err := delivery.PutEmail(ctx, f.Keys, &appID, delivery.EmailInput{Host: &host, From: &from}, nil, "test"); err != nil {
				return err
			}
			if err := notifications.SetPrefs(ctx, a.ID(), user, []notifications.Pref{{Category: "rls", InApp: true}}); err != nil {
				return err
			}
			if _, _, err := modrules.PutBlocklist(ctx, a.ID(), "test", modrules.Blocklist{Name: "rls", Mode: modrules.ModeWord, Words: []string{"rls"}}); err != nil {
				return err
			}
			if _, err := modrules.SaveBan(ctx, a.ID(), modrules.Ban{UserID: user, CreatedBy: "test"}); err != nil {
				return err
			}
			if _, err := users.MarkActive(ctx, a.ID(), user, time.Now()); err != nil {
				return err
			}
			if err := usage.Rollup(ctx, a.ID(), time.Now(), time.Now()); err != nil {
				return err
			}
			if _, err := moderation.ReportUser(ctx, f.Keys, a.ID(), messages.Caller{Server: true}, string(user), "", "rls"); err != nil {
				return err
			}
			if err := audit.App(ctx, a.ID(), "server", "test.row", "rls", nil); err != nil {
				return err
			}
			return users.MuteUser(ctx, a.ID(), user, "rls-contact", nil)
		})
		aid := a.ID()
		if err := dashboard.Grant(ctx, f.DB, uuid.New(), &aid, dashboard.RoleAppViewer, "test"); err != nil {
			t.Fatal(err)
		}
	}
	if err := dashboard.Grant(ctx, f.DB, uuid.New(), nil, dashboard.RoleInstanceAdmin, "test"); err != nil {
		t.Fatal(err)
	}
	if err := f.DB.InInstance(ctx, func(ctx context.Context) error { _, err := f.Keys.DataKey(ctx, uuid.Nil); return err }); err != nil {
		t.Fatal(err)
	}

	admin := dbtest.Conn(t, f.DBT.AdminDSN)
	tables := parleyTables(t, admin)

	t.Run("architecture: every table has a policy or is exempt", func(t *testing.T) {
		for _, ti := range tables {
			if db.IsExemptFromRLS(ti.name) {
				continue
			}
			if !ti.rls || !ti.force || ti.policies == 0 {
				t.Errorf("table %s has no forced row-level security policy and is not on the exempt list (internal/db/rls.go)", ti.name)
			}
			if !ti.hasAppID {
				t.Errorf("table %s has a policy but no app_id column", ti.name)
			}
		}
	})

	app := dbtest.Conn(t, f.DBT.AppDSN)
	count := func(t *testing.T, appID, reader, table string) (mine, foreign int) {
		t.Helper()
		tx, err := app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `SELECT set_config('parley.app_id', $1, true), set_config('parley.instance_reader', $2, true)`, appID, reader); err != nil {
			t.Fatal(err)
		}
		want := any(nil)
		if appID != "" {
			want = appID
		}
		err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE app_id IS NOT DISTINCT FROM $1::uuid),
			count(*) FILTER (WHERE app_id IS DISTINCT FROM $1::uuid) FROM `+pgx.Identifier{table}.Sanitize(), want).Scan(&mine, &foreign)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		return mine, foreign
	}
	acme := f.Acme.ID().String()
	for _, ti := range tables {
		if !ti.hasAppID || db.IsExemptFromRLS(ti.name) {
			continue
		}
		t.Run(ti.name, func(t *testing.T) {
			if _, foreign := count(t, "", "off", ti.name); foreign != 0 {
				t.Errorf("without parley.app_id: %d app rows visible, want only instance rows", foreign)
			}
			mine, foreign := count(t, acme, "off", ti.name)
			if foreign != 0 {
				t.Errorf("with acme set: %d rows of other apps visible", foreign)
			}
			if mine == 0 {
				t.Errorf("with acme set: no acme rows; write acme rows to %s in this test, or the isolation check proves nothing", ti.name)
			}
		})
	}

	t.Run("event_log needs instance_reader for other apps", func(t *testing.T) {
		if _, foreign := count(t, acme, "off", "event_log"); foreign != 0 {
			t.Fatalf("acme sees %d event_log rows of other apps", foreign)
		}
		var apps int
		tx, err := app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		_, _ = tx.Exec(ctx, `SELECT set_config('parley.instance_reader', 'on', true)`)
		if err := tx.QueryRow(ctx, `SELECT count(DISTINCT app_id) FROM event_log`).Scan(&apps); err != nil {
			t.Fatal(err)
		}
		if apps < 2 {
			t.Fatalf("the instance reader sees event_log rows of %d apps, want 2", apps)
		}
	})

	t.Run("a query through the app engine without an app sees no app rows", func(t *testing.T) {
		err := f.DB.InInstance(ctx, func(ctx context.Context) error {
			var n int
			if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Errorf("InInstance sees %d users", n)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

// A nested call with another scope joins the outer transaction for its own work only: after it, the outer
// transaction sees its own app's rows again and no other app's rows (D-204).
func TestNestedScopeComesBack(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	ctx := context.Background()
	count := func(ctx context.Context) int {
		var n int
		if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	err := f.DB.InApp(ctx, f.Acme.ID(), func(ctx context.Context) error {
		before := count(ctx)
		if before == 0 {
			t.Fatal("acme has no users")
		}
		if err := f.DB.InInstance(ctx, func(ctx context.Context) error {
			if n := count(ctx); n != 0 {
				t.Errorf("the nested instance scope sees %d user rows", n)
			}
			return nil
		}); err != nil {
			return err
		}
		if err := f.DB.InApp(ctx, f.Other.ID(), func(context.Context) error { return nil }); err != nil {
			return err
		}
		if after := count(ctx); after != before {
			t.Errorf("after nested calls the outer transaction sees %d user rows, want %d", after, before)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
