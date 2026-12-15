// Command parley is the Parley server and its operator commands (§4.2).
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/backup"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/migrations"
	"github.com/alternayte/parley/internal/outbound"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/records/export"
	"github.com/alternayte/parley/internal/tokens"
)

type command struct {
	name, usage string
	run         func(ctx context.Context, args []string) error
}

var commands = []command{
	{"serve", "serve [--role api|worker|all]: run the server", serve},
	{"migrate", "migrate: apply migrations with the owner connection (PARLEY_OWNER_DATABASE_URL)", migrate},
	{"openapi", "openapi [--out dir]: write the OpenAPI document and JSON Schemas, with no database", openapi},
	{"doctor", "doctor [--json] [--check name,...]: run every check of the instance and print pass or fail with a reason", doctor},
	{"admin", "admin create-user <email> | reset-password <email> | grant <email> <role> [--app <id>] | revoke <email> [--app <id>] | setup-link <email>: dashboard accounts", admin},
	{"app", "app create <name> | list | rotate-secret <id> | export <id|name> --out <dir> [--with-keys --key-file <path>] | import --from <dir> --key-file <path>: apps, and moving an app between instances", appCmd},
	{"record", "record verify <cid> --app <id> | verify --export <dir> [--public-key <base64>] | public-key: check record chains", recordCmd},
	{"backup", "backup --out <dir>: dump the database, the object store and the key files into a new folder (PARLEY_ADMIN_DATABASE_URL)", backupCmd},
	{"restore", "restore --from <dir> [--verify]: load a backup into an empty database and store, then compare the content (PARLEY_ADMIN_DATABASE_URL)", restoreCmd},
	{"upgrade", "upgrade check [--feed url|path|-] [--current version] [--json]: list the newer releases, their migrations and breaking changes", upgradeCmd},
	{"dispatch", "dispatch reset: set every dispatcher cursor to now after a restore or a moved cluster (owner connection)", dispatchCmd},
	{"secrets", "secrets rotate-master --new-key <base64> | --new-key-file <path>: re-wrap all data keys", secrets},
	{"token", "token user <app_id> <user_id> [--ttl 1h] | token server <app_id>: print a token for tests | token access --name <name> --scopes read,write,... [--app <id>] [--kind agent] [--days 90]: print a new access token for the remote CLI", token},
	{"login", "login <url> [--token <pk_...> | --token-file <path> | --token -] [--context name] [--app app]: sign in the remote CLI (without a token: approve a code in the dashboard)", login},
	{"logout", "logout [--context name]: forget a login", logout},
	{"context", "context [list] | use <name> [--app app]: the instances that the CLI knows", contextCmd},
	{"api", "api <METHOD> </path> [--data <json>|@file|-] [--app app] [--dry-run]: call any route and print the answer", apiCmd},
	{"plan", "plan [-f parley.yaml] [--app app] [--json]: list what apply would change", planOrApply(false)},
	{"apply", "apply [-f parley.yaml] [--app app] [--dry-run] [--json]: apply the file in one transaction; a value ${NAME} reads the environment variable NAME and ${file:PATH} reads a file", planOrApply(true)},
	{"export", "export [-o parley.yaml] [--app app] [--json]: write the configuration of an app", exportCmd},
	{"mcp", "mcp [--context name]: serve the MCP tools over stdio with the CLI login", mcpCmd},
	{"version", "version: print the version", func(context.Context, []string) error { fmt.Println(app.Version); return nil }},
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) < 2 || os.Args[1] == "help" || os.Args[1] == "-h" || os.Args[1] == "--help" {
		usage(os.Stdout)
		return
	}
	for _, c := range allCommands() {
		if c.name == os.Args[1] {
			if err := c.run(ctx, os.Args[2:]); err != nil {
				var ee *exitError
				if errors.As(err, &ee) {
					if ee.msg != "" {
						fmt.Fprintln(os.Stderr, "parley "+c.name+": "+ee.msg)
					}
					os.Exit(ee.code)
				}
				fmt.Fprintln(os.Stderr, "parley "+c.name+": "+err.Error())
				os.Exit(1)
			}
			return
		}
	}
	fmt.Fprintf(os.Stderr, "parley: unknown command %q\n\n", os.Args[1])
	usage(os.Stderr)
	os.Exit(2)
}

// allCommands adds the remote resource commands to the server commands.
func allCommands() []command {
	out := append([]command{}, commands...)
	for name := range resources {
		out = append(out, command{name: name, run: resourceCmd(name)})
	}
	return out
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "Usage: parley <command> [arguments]")
	fmt.Fprintln(w)
	for _, c := range commands {
		fmt.Fprintln(w, "  parley "+c.usage)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Remote commands (after parley login), with exit codes 0 ok, 2 usage, 3 not found, 4 conflict, 5 permission, 6 server:")
	for _, u := range resourceUsage() {
		fmt.Fprintln(w, "  parley "+u)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Server commands take PARLEY_* environment variables. Remote commands read the login of parley login,")
	fmt.Fprintln(w, "or PARLEY_URL and PARLEY_TOKEN.")
}

func logger() *slog.Logger {
	level := slog.LevelInfo
	if os.Getenv("PARLEY_LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
}

func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	role := fs.String("role", "", "api, worker or all (default PARLEY_ROLE or all)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := app.LoadConfig()
	if err != nil {
		return err
	}
	if *role != "" {
		cfg.Role = *role
		if cfg.Role != "all" && cfg.Role != "api" && cfg.Role != "worker" {
			return errors.New("--role must be all, api or worker")
		}
	}
	log := logger()
	slog.SetDefault(log)
	s, err := app.New(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer s.Close()
	if cfg.BootstrapEmail != "" {
		need, err := dashboard.NeedsBootstrap(ctx, s.DB)
		if err != nil {
			return fmt.Errorf("check for an instance admin: %w (run parley migrate first)", err)
		}
		if need {
			link, err := dashboard.IssueSetupLink(ctx, s.DB, cfg.PublicURL, cfg.BootstrapEmail)
			if err != nil {
				return err
			}
			// The link is a one-time credential for the operator; it goes to the terminal, not to the JSON log.
			fmt.Fprintf(os.Stderr, "\nNo instance admin exists. Open this link within 24 hours to set the password of %s:\n\n  %s\n\n", cfg.BootstrapEmail, link)
		}
	}
	return s.Run(ctx)
}

func migrate(ctx context.Context, _ []string) error {
	cfg, err := app.LoadConfig()
	if err != nil {
		return err
	}
	if cfg.OwnerDatabaseURL == "" {
		return errors.New("PARLEY_OWNER_DATABASE_URL is not set: set it to the parley_owner connection URL")
	}
	owner, err := db.WithSchema(cfg.OwnerDatabaseURL)
	if err != nil {
		return err
	}
	sets, after, done, err := migrations.All(ctx, owner)
	if err != nil {
		return err
	}
	defer done()
	n, err := db.Migrate(ctx, cfg.OwnerDatabaseURL, db.MigrateOptions{Partitions: cfg.DispatchPartitions, Sets: sets, After: after, Log: logger()})
	if err != nil {
		return err
	}
	fmt.Printf("applied %d migrations\n", n)
	return nil
}

// keepChecks leaves only the named checks in d and sets d.Pass from them.
func keepChecks(d *app.Diagnosis, names []string) error {
	want := map[string]bool{}
	for _, n := range names {
		want[strings.TrimSpace(n)] = true
	}
	var kept []app.Check
	for _, c := range d.Checks {
		if want[c.Name] {
			kept = append(kept, c)
			delete(want, c.Name)
		}
	}
	for n := range want {
		return fmt.Errorf("unknown check %q", n)
	}
	d.Checks = kept
	d.Pass = true
	for _, c := range kept {
		d.Pass = d.Pass && c.Pass
	}
	return nil
}

func openapi(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("openapi", flag.ContinueOnError)
	out := fs.String("out", "", "directory for openapi.json and schemas/ (default: print the document)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := app.NewForOpenAPI(ctx)
	if err != nil {
		return err
	}
	defer s.Close()
	doc, err := json.MarshalIndent(s.API.OpenAPI(), "", "  ")
	if err != nil {
		return err
	}
	if *out == "" {
		_, err = os.Stdout.Write(append(doc, '\n'))
		return err
	}
	// The schema folder is generated output: clear it so a renamed type leaves no stale file.
	if err := os.RemoveAll(filepath.Join(*out, "schemas")); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(*out, "schemas"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, "openapi.json"), append(doc, '\n'), 0o644); err != nil {
		return err
	}
	// The Go and .NET server SDK generators read OpenAPI 3.0.
	down, err := s.API.OpenAPI().Downgrade()
	if err != nil {
		return fmt.Errorf("make the OpenAPI 3.0 document: %w", err)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, down, "", "  "); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, "openapi-3.0.json"), append(pretty.Bytes(), '\n'), 0o644); err != nil {
		return err
	}
	schemas := s.API.OpenAPI().Components.Schemas.Map()
	names := make([]string, 0, len(schemas))
	for n := range schemas {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		b, err := json.MarshalIndent(schemas[n], "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(*out, "schemas", n+".json"), append(b, '\n'), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func doctor(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	only := fs.String("check", "", "report only these checks, by name, comma separated (for example migrations)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := app.LoadConfig()
	if err != nil {
		return err
	}
	in := app.DiagnoseInput{QueueBoxURL: cfg.QueueBoxURL}
	master, err := apps.LoadMasterKey(cfg.MasterKey, cfg.MasterKeyFile)
	in.MasterKey = err
	if err == nil {
		if in.Keys, err = apps.NewKeyring(master); err != nil {
			in.MasterKey = err
		}
	}
	if in.RootCAs, err = outbound.RootPool(cfg.ExtraCAFile); err != nil {
		return err
	}
	push := app.NewPushEnv(cfg, in.RootCAs)
	in.Push = &push
	if cfg.DatabaseURL != "" {
		if in.DB, in.DBErr = db.Open(ctx, cfg.DatabaseURL); in.DB != nil {
			defer in.DB.Close()
		}
	}
	in.Store, in.StoreErr = files.Open(ctx, cfg.Storage, cfg.S3Endpoint)
	d := app.Diagnose(ctx, in)
	if *only != "" {
		if err := keepChecks(d, strings.Split(*only, ",")); err != nil {
			return &exitError{code: 2, msg: err.Error()}
		}
	}
	failed := !d.Pass
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(d)
	} else {
		for _, c := range d.Checks {
			mark := "pass"
			if !c.Pass {
				mark = "FAIL"
			}
			line := fmt.Sprintf("%-4s  %s", mark, c.Name)
			if c.Reason != "" {
				line += ": " + c.Reason
			}
			fmt.Println(line)
		}
	}
	if failed {
		return errors.New("one or more checks failed")
	}
	return nil
}

// open connects with the app role and the master key.
func open(ctx context.Context) (app.Config, *db.DB, *apps.Service, error) {
	cfg, err := app.LoadConfig()
	if err != nil {
		return cfg, nil, nil, err
	}
	if cfg.DatabaseURL == "" {
		return cfg, nil, nil, errors.New("PARLEY_DATABASE_URL is not set")
	}
	master, err := apps.LoadMasterKey(cfg.MasterKey, cfg.MasterKeyFile)
	if err != nil {
		return cfg, nil, nil, err
	}
	keys, err := apps.NewKeyring(master)
	if err != nil {
		return cfg, nil, nil, err
	}
	d, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return cfg, nil, nil, err
	}
	return cfg, d, &apps.Service{DB: d, Keys: keys}, nil
}

func readPassword() (string, error) {
	if v := os.Getenv("PARLEY_ADMIN_PASSWORD"); v != "" {
		return v, nil
	}
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	if err != nil {
		return "", err
	}
	p := strings.TrimRight(string(b), "\r\n")
	if p == "" {
		return "", errors.New("give the password on standard input or in PARLEY_ADMIN_PASSWORD")
	}
	return p, nil
}

func admin(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("use admin create-user <email>, admin reset-password <email>, admin grant <email> <role> [--app <id>], admin revoke <email> [--app <id>] or admin setup-link <email>")
	}
	cfg, d, _, err := open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	dsn, _ := db.WithSchema(cfg.DatabaseURL)
	capture := dashboard.NewLinkCapture()
	acc, err := dashboard.Open(ctx, dashboard.Options{DSN: dsn, PublicURL: cfg.PublicURL, MaxConns: 2, Sender: capture})
	if err != nil {
		return err
	}
	defer acc.Close()
	switch args[0] {
	case "create-user":
		fs := flag.NewFlagSet("admin create-user", flag.ContinueOnError)
		instance := fs.Bool("instance-admin", true, "make the account an instance admin")
		if len(args) < 2 {
			return errors.New("usage: parley admin create-user <email> [--instance-admin=false] (password on standard input)")
		}
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		password, err := readPassword()
		if err != nil {
			return err
		}
		id, err := acc.CreateAccount(ctx, args[1], password)
		if err != nil {
			return err
		}
		if *instance {
			if err := dashboard.Grant(ctx, d, id, nil, dashboard.RoleInstanceAdmin, "cli"); err != nil {
				return err
			}
		}
		fmt.Println(id)
		return nil
	case "grant":
		fs := flag.NewFlagSet("admin grant", flag.ContinueOnError)
		appID := fs.String("app", "", "app ID for an app role")
		if len(args) < 3 {
			return errors.New("usage: parley admin grant <email> <role> [--app <id>]")
		}
		if err := fs.Parse(args[3:]); err != nil {
			return err
		}
		u, err := acc.Auth.GetUserByEmail(ctx, args[1])
		if err != nil {
			return fmt.Errorf("no account with email %s", args[1])
		}
		id, err := uuid.Parse(u.ID)
		if err != nil {
			return err
		}
		var app *uuid.UUID
		if *appID != "" {
			a, err := uuid.Parse(*appID)
			if err != nil {
				return errors.New("--app must be an app ID")
			}
			app = &a
		}
		return dashboard.Grant(ctx, d, id, app, args[2], "cli")
	case "revoke":
		fs := flag.NewFlagSet("admin revoke", flag.ContinueOnError)
		appID := fs.String("app", "", "app ID for an app role; leave out for the instance role")
		if len(args) < 2 {
			return errors.New("usage: parley admin revoke <email> [--app <id>]")
		}
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		u, err := acc.Auth.GetUserByEmail(ctx, args[1])
		if err != nil {
			return fmt.Errorf("no account with email %s", args[1])
		}
		id, err := uuid.Parse(u.ID)
		if err != nil {
			return err
		}
		var app *uuid.UUID
		if *appID != "" {
			a, err := uuid.Parse(*appID)
			if err != nil {
				return errors.New("--app must be an app ID")
			}
			app = &a
		}
		return dashboard.Revoke(ctx, d, id, app, "cli")
	case "reset-password":
		if len(args) < 2 {
			return errors.New("usage: parley admin reset-password <email>")
		}
		link, err := acc.ResetLink(ctx, capture, cfg.PublicURL, args[1])
		if err != nil {
			return err
		}
		fmt.Println(link)
		return nil
	case "setup-link":
		if len(args) < 2 {
			return errors.New("usage: parley admin setup-link <email>")
		}
		link, err := dashboard.IssueSetupLink(ctx, d, cfg.PublicURL, args[1])
		if err != nil {
			return err
		}
		fmt.Println(link)
		return nil
	}
	return fmt.Errorf("unknown admin command %q", args[0])
}

func appCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("use app create <name>, app list, app rotate-secret <id>, app export <id|name> --out <dir> or app import --from <dir>")
	}
	if args[0] == "export" || args[0] == "import" {
		return appMove(ctx, args[0], args[1:])
	}
	_, d, svc, err := open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	switch args[0] {
	case "create":
		if len(args) < 2 {
			return errors.New("usage: parley app create <name>")
		}
		created, err := svc.Create(ctx, strings.Join(args[1:], " "), "cli")
		if err != nil {
			return err
		}
		if err := d.InApp(ctx, created.App.ID(), func(ctx context.Context) error {
			return channeltypes.EnsureDefault(ctx, created.App.ID())
		}); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"id": created.App.ID().String(), "name": created.App.Name,
			"api_key": created.App.APIKey, "secret": created.Secret})
	case "list":
		var list []*apps.App
		if err := d.InInstance(ctx, func(ctx context.Context) error {
			var err error
			list, err = apps.List(ctx)
			return err
		}); err != nil {
			return err
		}
		for _, a := range list {
			fmt.Printf("%s  %-9s  %s  %s\n", a.ID(), a.Status, a.APIKey, a.Name)
		}
		return nil
	case "rotate-secret":
		if len(args) < 2 {
			return errors.New("usage: parley app rotate-secret <id>")
		}
		id, err := uuid.Parse(args[1])
		if err != nil {
			return errors.New("the app ID is not a UUID")
		}
		plain, info, err := svc.AddSecret(ctx, id, "cli")
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"secret_id": info.ID.String(), "secret": plain,
			"next": "move token signing to the new secret, then revoke the old one in the dashboard"})
	}
	return fmt.Errorf("unknown app command %q", args[0])
}

// appMove runs parley app export and parley app import (REQ-OPS-005).
func appMove(ctx context.Context, verb string, args []string) error {
	fs := flag.NewFlagSet("app "+verb, flag.ContinueOnError)
	dir := fs.String("out", "", "export: a new folder for the export")
	from := fs.String("from", "", "import: the export folder")
	withKeys := fs.Bool("with-keys", false, "export: put the app's data key into the export, sealed with --key-file")
	keyFile := fs.String("key-file", "", "a file with 32 random bytes as base64 that seals the data key in the export")
	var target string
	if verb == "export" && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		target, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if target == "" && verb == "export" && fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	if verb == "export" && (target == "" || *dir == "") {
		return errors.New("usage: parley app export <id|name> --out <dir> [--with-keys --key-file <path>]")
	}
	if verb == "import" {
		*dir = *from
		if *dir == "" || *keyFile == "" {
			return errors.New("usage: parley app import --from <dir> --key-file <path>")
		}
	}
	if *withKeys != (*keyFile != "") && verb == "export" {
		return errors.New("--with-keys needs --key-file, and --key-file needs --with-keys")
	}
	cfg, d, svc, err := open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	store, err := files.Open(ctx, cfg.Storage, cfg.S3Endpoint)
	if err != nil {
		return err
	}
	versions, err := migrations.Versions()
	if err != nil {
		return err
	}
	o := backup.AppOptions{DB: d, Keys: svc.Keys, Store: store, Dir: *dir, Version: app.Version, Migrations: versions, Log: os.Stderr}
	if *keyFile != "" {
		if o.WrapKey, err = backup.ParseWrapKey(*keyFile); err != nil {
			return err
		}
	}
	if verb == "import" {
		pending, err := app.PendingMigrations(ctx, d)
		if err != nil {
			return err
		}
		if len(pending) > 0 {
			return fmt.Errorf("the database lacks %d migrations of this version: run parley migrate first", len(pending))
		}
		res, err := backup.ImportApp(ctx, o)
		if err != nil {
			return err
		}
		_ = json.NewEncoder(os.Stdout).Encode(res)
		if !res.Equal {
			return errors.New("the imported content differs from the export")
		}
		return nil
	}
	key, err := records.LoadAnchorKey(cfg.AnchorKey, cfg.AnchorKeyFile)
	if err != nil {
		return err
	}
	if key != nil {
		o.AnchorPublic = key.Public().(ed25519.PublicKey)
	}
	var id uuid.UUID
	if err := d.InInstance(ctx, func(ctx context.Context) error {
		if u, err := uuid.Parse(target); err == nil {
			id = u
			return nil
		}
		list, err := apps.List(ctx)
		for _, a := range list {
			if a.Name == target {
				id = a.ID()
			}
		}
		if err == nil && id == uuid.Nil {
			err = fmt.Errorf("no app %q", target)
		}
		return err
	}); err != nil {
		return err
	}
	m, err := backup.ExportApp(ctx, o, id)
	if err != nil {
		return err
	}
	var rows int64
	for _, t := range m.Tables {
		rows += t.Rows
	}
	fmt.Printf("export of %s in %s: %d tables, %d rows, %d objects\n", m.AppName, *dir, len(m.Tables), rows, len(m.Objects))
	if !m.WithKeys {
		fmt.Println("the export holds no keys: secrets and record content stay sealed, and parley app import refuses it")
	}
	return nil
}

// anchorPublic returns the public anchor key: --public-key, else the one of PARLEY_ANCHOR_KEY(_FILE).
func anchorPublic(flagValue string) (ed25519.PublicKey, error) {
	if flagValue != "" {
		b, err := base64.StdEncoding.DecodeString(flagValue)
		if err != nil || len(b) != ed25519.PublicKeySize {
			return nil, errors.New("--public-key must be the base64 of a 32-byte Ed25519 public key")
		}
		return ed25519.PublicKey(b), nil
	}
	cfg, err := app.LoadConfig()
	if err != nil {
		return nil, err
	}
	key, err := records.LoadAnchorKey(cfg.AnchorKey, cfg.AnchorKeyFile)
	if err != nil || key == nil {
		return nil, errors.Join(err, errors.New("no anchor key: give --public-key or set PARLEY_ANCHOR_KEY"))
	}
	return key.Public().(ed25519.PublicKey), nil
}

func recordCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("use record verify <cid> --app <id>, record verify --export <dir>, or record public-key")
	}
	if args[0] == "public-key" {
		pub, err := anchorPublic("")
		if err != nil {
			return err
		}
		fmt.Println(base64.StdEncoding.EncodeToString(pub))
		return nil
	}
	if args[0] != "verify" {
		return fmt.Errorf("unknown record command %q", args[0])
	}
	fs := flag.NewFlagSet("record verify", flag.ContinueOnError)
	appID := fs.String("app", "", "the app ID")
	dir := fs.String("export", "", "an unpacked full export with record_log.ndjson")
	pubFlag := fs.String("public-key", "", "the base64 anchor public key (default: from PARLEY_ANCHOR_KEY)")
	cid := ""
	rest := args[1:]
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		cid, rest = rest[0], rest[1:]
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	pub, err := anchorPublic(*pubFlag)
	if err != nil {
		return err
	}
	var rep records.ChainReport
	if *dir != "" {
		files, err := export.ReadDir(*dir)
		if err != nil {
			return err
		}
		if rep, err = export.VerifyFiles(files, pub); err != nil {
			return err
		}
	} else {
		if cid == "" || *appID == "" {
			return errors.New("usage: parley record verify <cid> --app <id>")
		}
		id, err := uuid.Parse(*appID)
		if err != nil {
			return errors.New("the app ID is not a UUID")
		}
		_, d, _, err := open(ctx)
		if err != nil {
			return err
		}
		defer d.Close()
		if err := d.InApp(ctx, id, func(ctx context.Context) error {
			var err error
			rep, err = records.Verify(ctx, id, cid, pub)
			return err
		}); err != nil {
			return err
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(rep); err != nil {
		return err
	}
	if !rep.Valid {
		return fmt.Errorf("the chain breaks at rseq %d: %s", rep.BrokenRSeq, rep.Reason)
	}
	return nil
}

func secrets(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "rotate-master" {
		return errors.New("use secrets rotate-master --new-key <base64> or --new-key-file <path>")
	}
	fs := flag.NewFlagSet("secrets rotate-master", flag.ContinueOnError)
	newKey := fs.String("new-key", "", "new master key, base64 of 32 bytes")
	newKeyFile := fs.String("new-key-file", "", "file that holds the new master key")
	generate := fs.Bool("generate", false, "print a new random master key and exit")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *generate {
		k, err := apps.NewKey()
		if err != nil {
			return err
		}
		fmt.Println(base64.StdEncoding.EncodeToString(k))
		return nil
	}
	cfg, d, _, err := open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	oldKey, err := apps.LoadMasterKey(cfg.MasterKey, cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	next, err := apps.LoadMasterKey(*newKey, *newKeyFile)
	if err != nil {
		return fmt.Errorf("new key: %w", err)
	}
	n, err := apps.RotateMaster(ctx, d, oldKey, next)
	if err != nil {
		return err
	}
	fmt.Printf("re-wrapped %d data keys; set PARLEY_MASTER_KEY to the new key and restart every node\n", n)
	return nil
}

func token(ctx context.Context, args []string) error {
	if len(args) >= 1 && args[0] == "access" {
		return accessToken(ctx, args[1:])
	}
	if len(args) < 2 || (args[0] != "user" && args[0] != "server") {
		return errors.New("use token user <app_id> <user_id> [--ttl 1h], token server <app_id> or token access --name <name> --scopes <list>")
	}
	_, d, svc, err := open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	appID, err := uuid.Parse(args[1])
	if err != nil {
		return errors.New("the app ID is not a UUID")
	}
	var secret [][]byte
	if err := d.InApp(ctx, appID, func(ctx context.Context) error {
		var err error
		secret, err = svc.ActiveSecrets(ctx, appID)
		return err
	}); err != nil {
		return err
	}
	if len(secret) == 0 {
		return errors.New("the app has no active secret")
	}
	now := time.Now()
	var tok string
	if args[0] == "server" {
		tok, err = auth.SignServerToken(secret[len(secret)-1], now)
	} else {
		if len(args) < 3 {
			return errors.New("usage: parley token user <app_id> <user_id> [--ttl 1h]")
		}
		fs := flag.NewFlagSet("token user", flag.ContinueOnError)
		ttl := fs.Duration("ttl", time.Hour, "token lifetime")
		if err := fs.Parse(args[3:]); err != nil {
			return err
		}
		uid, perr := ids.ParseUserID(args[2])
		if perr != nil {
			return perr
		}
		tok, err = auth.SignUserToken(secret[len(secret)-1], uid, *ttl, now)
	}
	if err != nil {
		return err
	}
	fmt.Println(tok)
	return nil
}

// accessToken creates an access token (pk_) on the node, for the first login of the remote CLI without the dashboard.
// Whoever can run commands with the node environment already has the database, so this grants nothing new. The audit
// log records it with the actor cli.
func accessToken(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("token access", flag.ContinueOnError)
	name := fs.String("name", "", "the token name")
	scopes := fs.String("scopes", "", "comma-separated: read, write, admin, records, audit")
	appArg := fs.String("app", "", "the app ID of an app token; leave out for an instance token")
	kind := fs.String("kind", "agent", "person, agent or ci")
	days := fs.Int("days", 90, "days until the token expires (1 to 365)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || *scopes == "" {
		return errors.New("usage: parley token access --name <name> --scopes read,write,... [--app <id>] [--kind agent] [--days 90]")
	}
	_, d, _, err := open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	in := tokens.Input{Name: *name, Kind: *kind, Scopes: strings.Split(*scopes, ","), TTL: time.Duration(*days) * 24 * time.Hour}
	var secret string
	run := func(ctx context.Context) error {
		_, s, err := tokens.Create(ctx, in, "cli", time.Now())
		secret = s
		return err
	}
	if *appArg != "" {
		id, perr := uuid.Parse(*appArg)
		if perr != nil {
			return errors.New("--app is not an app ID")
		}
		in.AppID = &id
		err = d.InApp(ctx, id, run)
	} else {
		err = d.InInstance(ctx, run)
	}
	if err != nil {
		return err
	}
	fmt.Println(secret)
	return nil
}

// dispatchCmd runs parley dispatch reset (§17 cursor safety).
func dispatchCmd(ctx context.Context, args []string) error {
	if len(args) != 1 || args[0] != "reset" {
		return errors.New("usage: parley dispatch reset")
	}
	cfg, err := app.LoadConfig()
	if err != nil {
		return err
	}
	if cfg.OwnerDatabaseURL == "" {
		return errors.New("PARLEY_OWNER_DATABASE_URL is not set: set it to the parley_owner connection URL")
	}
	d, err := db.Open(ctx, cfg.OwnerDatabaseURL)
	if err != nil {
		return err
	}
	defer d.Close()
	var r events.ResetResult
	if err := d.AsInstanceReader(ctx, func(ctx context.Context) error {
		r, err = events.Reset(ctx, delivery.Consumer)
		return err
	}); err != nil {
		return err
	}
	fmt.Printf("reset %d dispatcher cursors to now; clients with an older cursor get resync_required\n", r.Partitions)
	if r.Skipped > 0 {
		fmt.Printf("%d events were not dispatched before the reset: their webhook, bridge and push deliveries are lost\n", r.Skipped)
	}
	return nil
}

func backupOptions(ctx context.Context, dir string) (backup.Options, error) {
	cfg, err := app.LoadConfig()
	if err != nil {
		return backup.Options{}, err
	}
	store, err := files.Open(ctx, cfg.Storage, cfg.S3Endpoint)
	if err != nil {
		return backup.Options{}, err
	}
	return backup.Options{AdminURL: os.Getenv("PARLEY_ADMIN_DATABASE_URL"), Dir: dir, Store: store, Version: app.Version, Log: os.Stderr,
		Keys: backup.Keys{MasterFile: cfg.MasterKeyFile, Master: cfg.MasterKey, AnchorFile: cfg.AnchorKeyFile, Anchor: cfg.AnchorKey}}, nil
}

// backupCmd runs parley backup (§17).
func backupCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	out := fs.String("out", "", "a new folder for the backup")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("usage: parley backup --out <dir>")
	}
	o, err := backupOptions(ctx, *out)
	if err != nil {
		return err
	}
	m, err := backup.Backup(ctx, o)
	if err != nil {
		return err
	}
	var rows int64
	for _, t := range m.Tables {
		rows += t.Rows
	}
	fmt.Printf("backup in %s: %d tables, %d rows, %d objects\n", *out, len(m.Tables), rows, len(m.Objects))
	fmt.Printf("%s holds the key files: keep it apart from the rest of the backup\n", filepath.Join(*out, "keys"))
	return nil
}

// restoreCmd runs parley restore (§17).
func restoreCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	from := fs.String("from", "", "the backup folder")
	verify := fs.Bool("verify", false, "compare every table and object with the backup")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" {
		return errors.New("usage: parley restore --from <dir> [--verify]")
	}
	o, err := backupOptions(ctx, *from)
	if err != nil {
		return err
	}
	r, err := backup.Restore(ctx, o, *verify)
	if r == nil {
		return err
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(r)
	} else {
		fmt.Printf("restored %d tables and %d objects\n", r.Tables, r.Objects)
		if r.Verified && len(r.Diff) == 0 {
			fmt.Println("verify: every table and object is equal to the backup")
		}
		for _, d := range r.Diff {
			fmt.Println("verify: " + d)
		}
		if r.Skipped > 0 {
			fmt.Printf("%d events were not dispatched when the backup was made: their deliveries are lost\n", r.Skipped)
		}
		fmt.Println("next: start QueueBox, run parley migrate, then start the nodes")
	}
	return err
}

// auditPurge runs parley audit purge (SI-16): with the owner connection it deletes the audit rows of an app that are
// older than a date, and for a deleted app also its record log rows and anchors (§16). It writes an instance audit
// row. This is the only way that audit rows are removed.
func auditPurge(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("audit purge", flag.ContinueOnError)
	appFlag := fs.String("app", "", "the app ID")
	beforeFlag := fs.String("before", "", "delete rows older than this date (YYYY-MM-DD or RFC 3339)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	appID, err := uuid.Parse(*appFlag)
	if err != nil || *beforeFlag == "" {
		return errors.New("usage: parley audit purge --app <id> --before <date>")
	}
	before, err := time.Parse(time.RFC3339, *beforeFlag)
	if err != nil {
		if before, err = time.Parse(time.DateOnly, *beforeFlag); err != nil {
			return errors.New("--before must be YYYY-MM-DD or an RFC 3339 time")
		}
	}
	cfg, err := app.LoadConfig()
	if err != nil {
		return err
	}
	if cfg.OwnerDatabaseURL == "" {
		return errors.New("PARLEY_OWNER_DATABASE_URL is not set: set it to the parley_owner connection URL")
	}
	d, err := db.Open(ctx, cfg.OwnerDatabaseURL)
	if err != nil {
		return err
	}
	defer d.Close()
	var status string
	if err := d.InInstance(ctx, func(ctx context.Context) error {
		status, err = apps.StatusOf(ctx, appID)
		return err
	}); err != nil {
		return err
	}
	var auditRows, recordRows int64
	if err := d.InApp(ctx, appID, func(ctx context.Context) error {
		if auditRows, err = audit.Purge(ctx, before); err != nil {
			return err
		}
		if status == apps.StatusDeleted || status == apps.StatusShredded {
			recordRows, err = records.PurgeDeletedApp(ctx, before)
		}
		return err
	}); err != nil {
		return err
	}
	if err := d.InInstance(ctx, func(ctx context.Context) error {
		return audit.Write(ctx, audit.Entry{Actor: "system:cli", Action: "audit.purged", Target: "app:" + appID.String(),
			Details: map[string]any{"before": before.UTC().Format(time.RFC3339), "audit_rows": auditRows, "record_rows": recordRows}})
	}); err != nil {
		return err
	}
	fmt.Printf("deleted %d audit rows and %d record log rows of app %s older than %s\n", auditRows, recordRows, appID, before.UTC().Format(time.RFC3339))
	return nil
}
