package backup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/files"
)

// AppFormat is the version of the app export folder layout (REQ-OPS-005).
const AppFormat = 1

// AppManifest describes an app export: `parley app export` writes it and `parley app import` checks it.
type AppManifest struct {
	Format     int                  `json:"format"`
	Version    string               `json:"version" doc:"The Parley version that made the export"`
	CreatedAt  time.Time            `json:"created_at"`
	AppID      uuid.UUID            `json:"app_id"`
	AppName    string               `json:"app_name"`
	Migrations []string             `json:"migrations" doc:"The migration versions of the exporting instance; the importing instance must have the same"`
	Tables     map[string]TableStat `json:"tables" doc:"Row count and an order-free content hash of each table file"`
	Objects    map[string]string    `json:"objects" doc:"SHA-256 of every object, by key"`
	WithKeys   bool                 `json:"with_keys" doc:"The export holds the app's data key, sealed with the operator's key"`
	Files      map[string]string    `json:"files" doc:"SHA-256 of app.json and data_key.json"`
}

// skipTables are app tables that an export leaves out: key material that moves only through data_key.json, live
// or short-lived state of the source instance, and rows that belong to the source instance's accounts.
var skipTables = map[string]bool{
	"data_keys":        true, // sealed with the source master key; data_key.json carries the key
	"event_log":        true, // the realtime and delivery log, kept 30 days; clients resync on the new instance
	"presence":         true,
	"idempotency_keys": true,
	"deliveries_log":   true,
	"exports":          true, // download links of the source instance
	"access_tokens":    true, // management tokens of the source instance's people
	"dashboard_roles":  true, // roles of the source instance's dashboard accounts
}

// objectPrefixes are the object store folders of an app that an export copies.
func objectPrefixes(app uuid.UUID) []string {
	return []string{"uploads/" + app.String() + "/", "media/" + app.String() + "/"}
}

// AppOptions are the inputs of ExportApp and ImportApp.
type AppOptions struct {
	DB         *db.DB
	Keys       *apps.Keyring
	Store      files.Store
	Dir        string
	Version    string
	Migrations []string
	// WrapKey seals the data key in the export, and opens it at import. Export leaves the key out when it is nil.
	WrapKey []byte
	// AnchorPublic is the anchor key of this instance. Export writes it into anchors that this instance signed, so
	// the importing instance can check them.
	AnchorPublic ed25519.PublicKey
	Log          io.Writer
}

func (o AppOptions) logf(format string, a ...any) {
	if o.Log != nil {
		_, _ = fmt.Fprintf(o.Log, format+"\n", a...)
	}
}

// table is an app table with the columns that an export carries: generated columns and serial IDs stay out, the
// importing instance makes its own.
type table struct {
	Name  string
	Cols  []string
	Types []string // format_type of each column
}

// isJSON reports whether column i holds json or jsonb. Such a column moves as its text, so that a JSON null stays
// apart from an SQL NULL.
func (t table) isJSON(i int) bool { return t.Types[i] == "jsonb" || t.Types[i] == "json" }

// select_ is the select list of an export: JSON columns as text.
func (t table) select_() string {
	q := make([]string, len(t.Cols))
	for i, c := range t.Cols {
		q[i] = pgx.Identifier{c}.Sanitize()
		if t.isJSON(i) {
			q[i] += "::text AS " + pgx.Identifier{c}.Sanitize()
		}
	}
	return strings.Join(q, ", ")
}

// insert_ is the statement that inserts a JSON array of exported rows.
func (t table) insert_() string {
	names := make([]string, len(t.Cols))
	exprs := make([]string, len(t.Cols))
	defs := make([]string, len(t.Cols))
	for i, c := range t.Cols {
		id := pgx.Identifier{c}.Sanitize()
		names[i], exprs[i], defs[i] = id, "r."+id, id+" "+t.Types[i]
		if t.isJSON(i) {
			exprs[i], defs[i] = "r."+id+"::"+t.Types[i], id+" text"
		}
	}
	return `INSERT INTO ` + pgx.Identifier{t.Name}.Sanitize() + ` (` + strings.Join(names, ", ") + `) SELECT ` + strings.Join(exprs, ", ") +
		` FROM jsonb_to_recordset($1::jsonb) AS r(` + strings.Join(defs, ", ") + `)`
}

// appTables lists the app tables in an order that satisfies their foreign keys (parents first).
func appTables(ctx context.Context) ([]table, error) {
	tx := drel.MustFromContext(ctx)
	rows, err := tx.Query(ctx, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p') AND NOT c.relispartition
		  AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'app_id' AND NOT a.attisdropped)
		ORDER BY c.relname`)
	if err != nil {
		return nil, fmt.Errorf("list app tables: %w", err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		if !skipTables[n] {
			names = append(names, n)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	deps := map[string][]string{}
	rows, err = tx.Query(ctx, `SELECT c.relname, p.relname FROM pg_constraint k
		JOIN pg_class c ON c.oid = k.conrelid JOIN pg_class p ON p.oid = k.confrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE k.contype = 'f' AND n.nspname = current_schema() AND c.oid <> p.oid`)
	if err != nil {
		return nil, fmt.Errorf("list foreign keys: %w", err)
	}
	for rows.Next() {
		var child, parent string
		if err := rows.Scan(&child, &parent); err != nil {
			rows.Close()
			return nil, err
		}
		deps[child] = append(deps[child], parent)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var order []string
	state := map[string]int{} // 1 visiting, 2 done
	var visit func(n string) error
	visit = func(n string) error {
		switch state[n] {
		case 1:
			return fmt.Errorf("foreign keys of %s form a cycle", n)
		case 2:
			return nil
		}
		state[n] = 1
		for _, p := range deps[n] {
			if slices.Contains(names, p) {
				if err := visit(p); err != nil {
					return err
				}
			}
		}
		state[n] = 2
		order = append(order, n)
		return nil
	}
	for _, n := range names {
		if err := visit(n); err != nil {
			return nil, err
		}
	}
	out := make([]table, 0, len(order))
	for _, n := range order {
		t, err := tableCols(ctx, n)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// tableCols lists the columns of a table without generated columns and serial IDs.
func tableCols(ctx context.Context, name string) (table, error) {
	t := table{Name: name}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT a.attname, format_type(a.atttypid, a.atttypmod) FROM pg_attribute a
		LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		WHERE a.attrelid = format('%I.%I', current_schema(), $1::text)::regclass AND a.attnum > 0 AND NOT a.attisdropped
		  AND a.attgenerated = '' AND a.attidentity = ''
		  AND coalesce(pg_get_expr(d.adbin, d.adrelid), '') NOT LIKE 'nextval(%'
		ORDER BY a.attnum`, name)
	if err != nil {
		return t, fmt.Errorf("list columns of %s: %w", name, err)
	}
	defer rows.Close()
	for rows.Next() {
		var c, typ string
		if err := rows.Scan(&c, &typ); err != nil {
			return t, err
		}
		t.Cols, t.Types = append(t.Cols, c), append(t.Types, typ)
	}
	return t, rows.Err()
}

// rowSum is an order-free sum of row hashes: the sum of the first 15 bytes of each line's SHA-256.
type rowSum struct {
	n   int64
	sum big.Int
}

func (r *rowSum) add(line []byte) {
	h := sha256.Sum256(line)
	r.n++
	r.sum.Add(&r.sum, new(big.Int).SetBytes(h[:15]))
}

func (r *rowSum) stat() TableStat { return TableStat{Rows: r.n, Hash: r.sum.String()} }

// readTable calls fn with each row of the app in t as canonical JSON (jsonb text), in pages of a cursor, so that no
// statement runs long. It runs in the transaction of ctx. With anchorKey set, anchors that this instance signed carry
// that key, so that another instance can check them.
func readTable(ctx context.Context, app uuid.UUID, t table, anchorKey []byte, fn func(line []byte) error) error {
	tx := drel.MustFromContext(ctx)
	cursor := "export_" + t.Name
	cols := t.select_()
	if t.Name == "record_anchors" && anchorKey != nil {
		cols = strings.Replace(cols, `"public_key"`, `coalesce("public_key", '\x`+hex.EncodeToString(anchorKey)+`'::bytea) AS "public_key"`, 1)
	}
	if _, err := tx.Exec(ctx, `DECLARE `+pgx.Identifier{cursor}.Sanitize()+` NO SCROLL CURSOR FOR SELECT to_jsonb(r)::text FROM (SELECT `+
		cols+` FROM `+pgx.Identifier{t.Name}.Sanitize()+` WHERE app_id = '`+app.String()+`'::uuid) r`); err != nil {
		return fmt.Errorf("read %s: %w", t.Name, err)
	}
	defer func() { _, _ = tx.Exec(context.WithoutCancel(ctx), `CLOSE `+pgx.Identifier{cursor}.Sanitize()) }()
	for {
		rows, err := tx.Query(ctx, `FETCH 1000 FROM `+pgx.Identifier{cursor}.Sanitize())
		if err != nil {
			return fmt.Errorf("read %s: %w", t.Name, err)
		}
		got := 0
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				return err
			}
			got++
			if err := fn([]byte(line)); err != nil {
				rows.Close()
				return err
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if got < 1000 {
			return nil
		}
	}
}

func dataKeyAAD(app uuid.UUID) []byte { return []byte("parley:app-export:data-key:" + app.String()) }

// sealedKey is data_key.json: the app's data key sealed with the operator's key.
type sealedKey struct {
	Ciphertext []byte `json:"ciphertext"`
	Nonce      []byte `json:"nonce"`
}

// ExportApp writes one app into a new folder: app.json, a table file per app table, the app's objects, data_key.json
// (only with a wrap key) and manifest.json. The rows come from one snapshot.
func ExportApp(ctx context.Context, o AppOptions, app uuid.UUID) (*AppManifest, error) {
	if entries, err := os.ReadDir(o.Dir); err == nil && len(entries) > 0 {
		return nil, fmt.Errorf("%s is not empty: give a new folder", o.Dir)
	}
	for _, d := range []string{o.Dir, filepath.Join(o.Dir, "tables"), filepath.Join(o.Dir, "objects")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	m := &AppManifest{Format: AppFormat, Version: o.Version, CreatedAt: time.Now().UTC(), AppID: app, Migrations: o.Migrations,
		Tables: map[string]TableStat{}, Objects: map[string]string{}, WithKeys: o.WrapKey != nil, Files: map[string]string{}}

	var appRow []byte
	if err := o.DB.InInstance(ctx, func(ctx context.Context) error {
		a, err := apps.Get(ctx, app)
		if err != nil {
			return err
		}
		m.AppName = a.Name
		return drel.MustFromContext(ctx).QueryRow(ctx, `SELECT to_jsonb(a)::text FROM apps a WHERE id = $1`, app).Scan(&appRow)
	}, drel.WithReadOnly()); err != nil {
		return nil, fmt.Errorf("read the app: %w", err)
	}
	if err := writeFile(o.Dir, "app.json", appRow, m); err != nil {
		return nil, err
	}

	err := o.DB.InApp(ctx, app, func(ctx context.Context) error {
		if _, err := drel.MustFromContext(ctx).Exec(ctx, `SET LOCAL TimeZone = 'UTC'`); err != nil {
			return err
		}
		if o.WrapKey != nil {
			key, err := o.Keys.DataKey(ctx, app)
			if err != nil {
				return err
			}
			ct, nonce, err := apps.Seal(o.WrapKey, key, dataKeyAAD(app))
			if err != nil {
				return err
			}
			b, _ := json.Marshal(sealedKey{Ciphertext: ct, Nonce: nonce})
			if err := writeFile(o.Dir, "data_key.json", b, m); err != nil {
				return err
			}
		}
		tables, err := appTables(ctx)
		if err != nil {
			return err
		}
		pub := []byte(o.AnchorPublic)
		if len(pub) == 0 {
			var anchors bool
			if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM record_anchors WHERE app_id = $1 AND public_key IS NULL)`,
				app).Scan(&anchors); err != nil {
				return err
			}
			if anchors {
				return errors.New("the app has record anchors and this instance has no anchor key: set PARLEY_ANCHOR_KEY or PARLEY_ANCHOR_KEY_FILE")
			}
			pub = nil
		}
		for _, t := range tables {
			f, err := os.OpenFile(filepath.Join(o.Dir, "tables", t.Name+".ndjson"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			w := bufio.NewWriter(f)
			var sum rowSum
			err = readTable(ctx, app, t, pub, func(line []byte) error {
				sum.add(line)
				_, err := w.Write(append(line, '\n'))
				return err
			})
			if err == nil {
				err = w.Flush()
			}
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			m.Tables[t.Name] = sum.stat()
			o.logf("%s: %d rows", t.Name, sum.n)
		}
		return nil
	}, drel.WithIsolation(drel.RepeatableRead), drel.WithReadOnly())
	if err != nil {
		return nil, err
	}

	prefixes := objectPrefixes(app)
	err = o.Store.List(ctx, func(key string) error {
		if !slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(key, p) }) {
			return nil
		}
		sum, err := copyOut(ctx, o.Store, key, filepath.Join(o.Dir, "objects", filepath.FromSlash(key)))
		if errors.Is(err, files.ErrNoObject) {
			return nil // deleted after the listing
		}
		if err != nil {
			return err
		}
		m.Objects[key] = sum
		return nil
	})
	if err != nil {
		return nil, err
	}
	o.logf("objects: %d", len(m.Objects))
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(o.Dir, "manifest.json"), b, 0o600); err != nil {
		return nil, err
	}
	return m, nil
}

func writeFile(dir, name string, b []byte, m *AppManifest) error {
	m.Files[name] = sha(b)
	return os.WriteFile(filepath.Join(dir, name), b, 0o600)
}

// ReadAppManifest reads and checks manifest.json of an app export.
func ReadAppManifest(dir string) (*AppManifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("%s is not a Parley app export: %w", dir, err)
	}
	var m AppManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("manifest.json is not valid: %w", err)
	}
	if m.Format != AppFormat {
		return nil, fmt.Errorf("the export has format %d; this version reads format %d", m.Format, AppFormat)
	}
	return &m, nil
}

// ImportResult is what ImportApp reports.
type ImportResult struct {
	AppID   uuid.UUID `json:"app_id"`
	AppName string    `json:"app_name"`
	Rows    int64     `json:"rows"`
	Objects int       `json:"objects"`
	// Equal is true when every table holds exactly the exported content after the import.
	Equal       bool     `json:"equal"`
	Differences []string `json:"differences,omitempty"`
}

// ErrAppExists refuses an import into an instance that already has the app, its name or its API key.
var ErrAppExists = errors.New("the instance already has this app, an app of this name or this API key")

// ImportApp loads an app export into this instance in one transaction, copies its objects, then compares the
// content of every table with the manifest. The export must hold the data key (export --with-keys), and the two
// instances must have the same migrations.
func ImportApp(ctx context.Context, o AppOptions) (*ImportResult, error) {
	m, err := ReadAppManifest(o.Dir)
	if err != nil {
		return nil, err
	}
	if !m.WithKeys {
		return nil, errors.New("the export holds no keys, so its secrets and record content cannot be read here: export again with --with-keys")
	}
	if o.WrapKey == nil {
		return nil, errors.New("the export holds its data key: give the key that it was sealed with (--key-file)")
	}
	if !slices.Equal(m.Migrations, o.Migrations) {
		return nil, fmt.Errorf("the export comes from Parley %s with other migrations than this version (%s): run the same version on both instances", m.Version, o.Version)
	}
	read := func(name string) ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(o.Dir, name))
		if err != nil {
			return nil, err
		}
		if sha(b) != m.Files[name] {
			return nil, fmt.Errorf("%s does not match the manifest", name)
		}
		return b, nil
	}
	appRow, err := read("app.json")
	if err != nil {
		return nil, err
	}
	sealedRaw, err := read("data_key.json")
	if err != nil {
		return nil, err
	}
	var sk sealedKey
	if err := json.Unmarshal(sealedRaw, &sk); err != nil {
		return nil, fmt.Errorf("data_key.json is not valid: %w", err)
	}
	dataKey, err := apps.Open(o.WrapKey, sk.Ciphertext, sk.Nonce, dataKeyAAD(m.AppID))
	if err != nil {
		return nil, errors.New("the key does not open data_key.json: give the key of export --key-file")
	}
	// Check every file before any change.
	for name, want := range m.Tables {
		var sum rowSum
		if err := eachLine(filepath.Join(o.Dir, "tables", name+".ndjson"), func(line []byte) error { sum.add(line); return nil }); err != nil {
			return nil, err
		}
		if sum.stat() != want {
			return nil, fmt.Errorf("tables/%s.ndjson does not match the manifest", name)
		}
	}
	for key, want := range m.Objects {
		b, err := fileSum(filepath.Join(o.Dir, "objects", filepath.FromSlash(key)))
		if err != nil || b != want {
			return nil, fmt.Errorf("object %s does not match the manifest", key)
		}
	}

	res := &ImportResult{AppID: m.AppID, AppName: m.AppName, Objects: len(m.Objects)}
	appExists := func(ctx context.Context) error {
		var exists bool
		if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM apps a, jsonb_populate_record(NULL::apps, $1::jsonb) r
			WHERE a.id = r.id OR a.api_key = r.api_key OR a.name = r.name)`, appRow).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrAppExists
		}
		return nil
	}
	if err := o.DB.InInstance(ctx, appExists, drel.WithReadOnly()); err != nil {
		return nil, err
	}
	// Objects of a deleted app with the same ID can still wait for the shred job: never write over one.
	for key := range m.Objects {
		r, err := o.Store.Get(ctx, key)
		if err == nil {
			_ = r.Close()
			return nil, fmt.Errorf("the object store already holds %s: %w", key, ErrAppExists)
		}
		if !errors.Is(err, files.ErrNoObject) {
			return nil, err
		}
	}
	var put []string
	for key := range m.Objects {
		if err := putFile(ctx, Options{Store: o.Store}, key, filepath.Join(o.Dir, "objects", filepath.FromSlash(key))); err != nil {
			dropAll(ctx, o.Store, put)
			return nil, err
		}
		put = append(put, key)
	}
	err = o.DB.InInstance(ctx, func(ctx context.Context) error {
		tx := drel.MustFromContext(ctx)
		if err := appExists(ctx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO apps SELECT * FROM jsonb_populate_record(NULL::apps, $1::jsonb)`, appRow); err != nil {
			return fmt.Errorf("insert the app: %w", err)
		}
		return o.DB.InApp(ctx, m.AppID, func(ctx context.Context) error {
			if _, err := drel.MustFromContext(ctx).Exec(ctx, `SET LOCAL TimeZone = 'UTC'`); err != nil {
				return err
			}
			if err := o.Keys.ImportDataKey(ctx, m.AppID, dataKey); err != nil {
				return err
			}
			tables, err := appTables(ctx)
			if err != nil {
				return err
			}
			for _, t := range tables {
				if _, ok := m.Tables[t.Name]; !ok {
					return fmt.Errorf("the export has no file for table %s: run the same version on both instances", t.Name)
				}
				n, err := insertTable(ctx, o.Dir, t)
				if err != nil {
					return err
				}
				res.Rows += n
				o.logf("%s: %d rows", t.Name, n)
			}
			return nil
		})
	})
	if err != nil {
		dropAll(ctx, o.Store, put)
		o.Keys.Forget(m.AppID)
		return nil, err
	}
	got := map[string]TableStat{}
	if err := o.DB.InApp(ctx, m.AppID, func(ctx context.Context) error {
		if _, err := drel.MustFromContext(ctx).Exec(ctx, `SET LOCAL TimeZone = 'UTC'`); err != nil {
			return err
		}
		tables, err := appTables(ctx)
		if err != nil {
			return err
		}
		for _, t := range tables {
			var sum rowSum
			if err := readTable(ctx, m.AppID, t, nil, func(line []byte) error { sum.add(line); return nil }); err != nil {
				return err
			}
			got[t.Name] = sum.stat()
		}
		return nil
	}, drel.WithIsolation(drel.RepeatableRead), drel.WithReadOnly()); err != nil {
		return nil, err
	}
	for _, name := range sortedKeys(m.Tables) {
		if got[name] != m.Tables[name] {
			res.Differences = append(res.Differences, fmt.Sprintf("%s: export %d rows, imported %d rows or other content", name, m.Tables[name].Rows, got[name].Rows))
		}
	}
	res.Equal = len(res.Differences) == 0
	return res, nil
}

// insertTable inserts the rows of one table file, 500 per statement.
func insertTable(ctx context.Context, dir string, t table) (int64, error) {
	tx := drel.MustFromContext(ctx)
	q := t.insert_()
	var n int64
	var batch bytes.Buffer
	count := 0
	flush := func() error {
		if count == 0 {
			return nil
		}
		batch.WriteByte(']')
		if _, err := tx.Exec(ctx, q, batch.String()); err != nil {
			return fmt.Errorf("insert into %s: %w", t.Name, err)
		}
		n += int64(count)
		batch.Reset()
		count = 0
		return nil
	}
	err := eachLine(filepath.Join(dir, "tables", t.Name+".ndjson"), func(line []byte) error {
		if count == 0 {
			batch.WriteByte('[')
		} else {
			batch.WriteByte(',')
		}
		batch.Write(line)
		count++
		if count == 500 {
			return flush()
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	return n, err
}

func eachLine(path string, fn func(line []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		if err := fn(sc.Bytes()); err != nil {
			return err
		}
	}
	return sc.Err()
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func dropAll(ctx context.Context, s files.Store, keys []string) {
	for _, k := range keys {
		_ = s.Delete(context.WithoutCancel(ctx), k)
	}
}

// ParseWrapKey reads an operator key file: 32 bytes as base64.
func ParseWrapKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the key file: %w", err)
	}
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(k) != apps.KeySize {
		return nil, errors.New("the key file must hold 32 random bytes as base64 (for example: head -c 32 /dev/urandom | base64)")
	}
	return k, nil
}
