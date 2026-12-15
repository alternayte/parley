package app_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/backup"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/migrations"
	"github.com/alternayte/parley/internal/privacy"
	"github.com/alternayte/parley/internal/testkit"
)

// schemaHost removes the host of $schema links, which name the node that answered.
var schemaHost = regexp.MustCompile(`"\$schema":"[^"]*"`)

func TestSCN_OPS_005_AppExportImport(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	ctx := context.Background()
	src := rf.N
	srv := rf.Server

	// Content of every kind: a standard channel with a thread, a reaction and an upload; a record channel with a
	// revision and an encrypted upload; a notification; an anchor of the record chain.
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	anaC, benC, raeC := rf.user(t, ana), rf.user(t, testkit.ID("ben")), rf.user(t, rae)
	root := anaC.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "Move me"}).JSON(t)["id"].(string)
	benC.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "A reply", "parent_id": root})
	benC.must(http.StatusOK, "POST", "/v1/messages/"+root+"/reactions", map[string]any{"type": "like"})
	plain := anaC.upload("messaging:t1", "notes.txt", []byte("standard upload content"))
	if plain.Status != http.StatusOK {
		t.Fatalf("upload: %d %s", plain.Status, plain.Body)
	}
	plainID := plain.JSON(t)["id"].(string)
	rec := raeC.must(http.StatusOK, "POST", "/v1/channels/review-rec/r1/messages", map[string]any{"text": "First notes", "confirm_name_guard": true}).JSON(t)
	raeC.must(http.StatusOK, "PATCH", "/v1/messages/"+rec["id"].(string), map[string]any{"text": "Second notes", "confirm_name_guard": true})
	sealed := raeC.upload("review-rec:r1", "photo.jpg", testkit.ExifJPEG(t))
	if sealed.Status != http.StatusOK {
		t.Fatalf("record upload: %d %s", sealed.Status, sealed.Body)
	}
	sealedID := sealed.JSON(t)["id"].(string)
	srv.must(http.StatusCreated, "POST", "/v1/notifications", map[string]any{"user_ids": []string{string(testkit.ID("ben"))},
		"category": "billing", "title": "Invoice ready", "body": "Your invoice is ready."})
	if _, err := privacy.Anchor(ctx, src.S.DB.InAppFunc(rf.Acme.ID()), rf.Acme.ID(), src.S.Anchor); err != nil {
		t.Fatal(err)
	}

	versions, err := migrations.Versions()
	if err != nil {
		t.Fatal(err)
	}
	wrap, err := apps.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	testkit.SecretBytes("export key", wrap)
	dir := filepath.Join(t.TempDir(), "acme")
	m, err := backup.ExportApp(ctx, backup.AppOptions{DB: src.S.DB, Keys: src.S.Keys, Store: src.S.Store, Dir: dir, Version: "test",
		Migrations: versions, WrapKey: wrap, AnchorPublic: src.S.Anchor.Public().(ed25519.PublicKey)}, rf.Acme.ID())
	if err != nil {
		t.Fatal(err)
	}
	if !m.WithKeys || m.Tables["messages"].Rows == 0 || m.Tables["record_log"].Rows == 0 || len(m.Objects) != 2 {
		t.Fatalf("manifest %+v", m)
	}
	// The export holds no plain data key and no message text of the record channel.
	raw, err := os.ReadFile(filepath.Join(dir, "tables", "record_log.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Second notes") {
		t.Fatal("record_log.ndjson holds plain text")
	}

	// An empty instance with its own master key and anchor key.
	env2 := testkit.New(t)
	otherAnchor := base64.StdEncoding.EncodeToString([]byte("another-instance-anchor-key-32b!"))
	dst := startNodeConfig(t, env2, "all", func(c *app.Config) { c.AnchorKey = otherAnchor }, nil)
	opts := backup.AppOptions{DB: dst.S.DB, Keys: dst.S.Keys, Store: dst.S.Store, Dir: dir, Version: "test", Migrations: versions, WrapKey: wrap}

	wrong, _ := apps.NewKey()
	bad := opts
	bad.WrapKey = wrong
	if _, err := backup.ImportApp(ctx, bad); err == nil || !strings.Contains(err.Error(), "does not open") {
		t.Fatalf("import with a wrong key: %v", err)
	}
	keyless := filepath.Join(t.TempDir(), "keyless")
	if _, err := backup.ExportApp(ctx, backup.AppOptions{DB: src.S.DB, Keys: src.S.Keys, Store: src.S.Store, Dir: keyless, Version: "test",
		Migrations: versions, AnchorPublic: src.S.Anchor.Public().(ed25519.PublicKey)}, rf.Acme.ID()); err != nil {
		t.Fatal(err)
	}
	nokey := opts
	nokey.Dir = keyless
	if _, err := backup.ImportApp(ctx, nokey); err == nil || !strings.Contains(err.Error(), "--with-keys") {
		t.Fatalf("import of a keyless export: %v", err)
	}

	res, err := backup.ImportApp(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Equal || res.Objects != 2 {
		t.Fatalf("import %+v", res)
	}
	if _, err := backup.ImportApp(ctx, opts); !errors.Is(err, backup.ErrAppExists) {
		t.Fatalf("second import: %v", err)
	}

	// The app's own secret signs tokens that the new instance accepts, and every view is the same.
	for path, viewers := range map[string][]string{
		"/v1/channels/messaging/t1/messages":  {"ana", "ben"},
		"/v1/messages/" + root + "/replies":   {"ana", "ben"},
		"/v1/channels/review-rec/r1/messages": {"ana", "rae", "eve"},
		"/v1/channels":                        {"ana", "ben", "rae", "eve"},
	} {
		for _, who := range viewers {
			id := testkit.ID(who)
			a := schemaHost.ReplaceAllString(string(src.user(t, rf.Acme, id).must(http.StatusOK, "GET", path, nil).Body), "")
			b := schemaHost.ReplaceAllString(string(dst.user(t, rf.Acme, id).must(http.StatusOK, "GET", path, nil).Body), "")
			if a != b {
				t.Fatalf("%s as %s differs:\nsource %s\nimport %s", path, who, a, b)
			}
		}
	}
	hist := string(dst.user(t, rf.Acme, eve).must(http.StatusOK, "GET", "/v1/channels/review-rec/r1/messages", nil).Body)
	if !strings.Contains(hist, "Second notes") {
		t.Fatalf("the record message does not decrypt after the import: %s", hist)
	}
	for _, d := range []struct {
		who ids.UserID
		id  string
	}{{ana, plainID}, {rae, sealedID}} {
		_, a, _ := src.user(t, rf.Acme, d.who).download("/v1/uploads/" + d.id)
		st, b, _ := dst.user(t, rf.Acme, d.who).download("/v1/uploads/" + d.id)
		if st != http.StatusOK || string(a) != string(b) || len(b) == 0 {
			t.Fatalf("upload %s: status %d, %d bytes, want %d bytes: %s", d.id, st, len(b), len(a), b)
		}
	}
	notes := func(n *node) string {
		return schemaHost.ReplaceAllString(string(n.user(t, rf.Acme, testkit.ID("ben")).must(http.StatusOK, "GET", "/v1/notifications", nil).Body), "")
	}
	if a, b := notes(src), notes(dst); a != b || !strings.Contains(b, "Invoice ready") {
		t.Fatalf("notifications differ:\nsource %s\nimport %s", a, b)
	}
	rep := dst.server(t, rf.Acme).must(http.StatusOK, "GET", "/v1/channels/review-rec/r1/record/verify", nil).JSON(t)
	srcPub := base64.StdEncoding.EncodeToString(src.S.Anchor.Public().(ed25519.PublicKey))
	if rep["valid"] != true || rep["anchors"].(float64) < 1 || !strings.Contains(toJSON(t, rep["foreign_keys"]), srcPub) {
		t.Fatalf("record verify after the import: %v", rep)
	}
}
