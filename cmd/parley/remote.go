package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/alternayte/parley/internal/app"
)

// Exit codes of the remote CLI (§15.5).
const (
	exitOK         = 0
	exitUsage      = 2
	exitNotFound   = 3
	exitConflict   = 4
	exitPermission = 5
	exitServer     = 6
)

// exitError ends the process with a code. The message goes to stderr unless it is empty.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func usageErr(format string, a ...any) error {
	return &exitError{code: exitUsage, msg: fmt.Sprintf(format, a...)}
}

// cliContext is one Parley instance that the CLI talks to.
type cliContext struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	App   string `json:"app,omitempty"` // the default app: an ID, a name or an API key
}

type cliConfig struct {
	Current  string                 `json:"current"`
	Contexts map[string]*cliContext `json:"contexts"`
}

// configPath is PARLEY_CLI_CONFIG, or parley/cli.json in the user config folder.
func configPath() (string, error) {
	if p := os.Getenv("PARLEY_CLI_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find the config folder: %w; set PARLEY_CLI_CONFIG", err)
	}
	return filepath.Join(dir, "parley", "cli.json"), nil
}

func loadConfig() (*cliConfig, string, error) {
	path, err := configPath()
	if err != nil {
		return nil, "", err
	}
	cfg := &cliConfig{Contexts: map[string]*cliContext{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, path, nil
	}
	if err != nil {
		return nil, "", err
	}
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, "", fmt.Errorf("read %s: %w", path, err)
	}
	if cfg.Contexts == nil {
		cfg.Contexts = map[string]*cliContext{}
	}
	return cfg, path, nil
}

// save writes the config with mode 0600: it holds tokens.
func (c *cliConfig) save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(c, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// opts are the flags that every remote command takes. Flags and positional arguments can come in any order.
type opts struct {
	pos     []string
	flags   map[string]string
	bools   map[string]bool
	context string
}

var boolFlags = map[string]bool{"json": true, "dry-run": true, "yes": true, "dead": true, "instance": true}

func parseOpts(args []string, valueFlags ...string) (*opts, error) {
	o := &opts{flags: map[string]string{}, bools: map[string]bool{}}
	takes := map[string]bool{"context": true, "app": true, "data": true, "query": true}
	for _, f := range valueFlags {
		takes[f] = true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if len(a) == 2 && a[0] == '-' && takes[a[1:]] {
			a = "-" + a // a short value flag such as -f or -o
		}
		if a == "--" {
			o.pos = append(o.pos, args[i+1:]...)
			break
		}
		name, ok := strings.CutPrefix(a, "--")
		if !ok || name == "" {
			o.pos = append(o.pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(name, "=")
		switch {
		case boolFlags[name]:
			o.bools[name] = !hasVal || val == "true"
		case takes[name]:
			if !hasVal {
				if i+1 >= len(args) {
					return nil, usageErr("--%s needs a value", name)
				}
				i++
				val = args[i]
			}
			o.flags[name] = val
		default:
			return nil, usageErr("unknown flag --%s", name)
		}
	}
	o.context = o.flags["context"]
	return o, nil
}

// body reads --data: inline JSON, @file, or - for stdin. It returns nil without --data.
func (o *opts) body() (json.RawMessage, error) {
	d, ok := o.flags["data"]
	if !ok {
		return nil, nil
	}
	var raw []byte
	var err error
	switch {
	case d == "-":
		raw, err = io.ReadAll(os.Stdin)
	case strings.HasPrefix(d, "@"):
		raw, err = os.ReadFile(d[1:])
	default:
		raw = []byte(d)
	}
	if err != nil {
		return nil, usageErr("read --data: %v", err)
	}
	if !json.Valid(raw) {
		return nil, usageErr("--data is not valid JSON")
	}
	return raw, nil
}

// remote is a connection to one context.
type remote struct {
	ctx    *cliContext
	app    string // the app flag, or the context default
	apiKey string
	http   *http.Client
}

func openRemote(o *opts) (*remote, error) {
	cfg, _, err := loadConfig()
	if err != nil {
		return nil, err
	}
	name := o.context
	if name == "" {
		name = cfg.Current
	}
	c := cfg.Contexts[name]
	if env := os.Getenv("PARLEY_URL"); env != "" && os.Getenv("PARLEY_TOKEN") != "" && o.context == "" {
		c = &cliContext{URL: env, Token: os.Getenv("PARLEY_TOKEN")}
	}
	if c == nil {
		return nil, usageErr("no login: run parley login <url> --token <pk_...> first")
	}
	r := &remote{ctx: c, app: c.App, http: &http.Client{Timeout: 60 * time.Second}}
	if a, ok := o.flags["app"]; ok {
		r.app = a
	}
	return r, nil
}

// request is one HTTP call of the CLI.
type request struct {
	Method  string          `json:"method"`
	URL     string          `json:"url"`
	AppKey  bool            `json:"app_key,omitempty"`
	Body    json.RawMessage `json:"body,omitempty"`
	needApp bool
}

// resolveApp turns --app (an ID, a name or an API key) into the API key that names the app.
func (r *remote) resolveApp(ctx context.Context) error {
	if r.app == "" || r.apiKey != "" {
		return nil
	}
	status, body, err := r.send(ctx, request{Method: http.MethodGet, URL: r.ctx.URL + "/v1/apps"})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return problemExit(status, body, false)
	}
	var list struct {
		Apps []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			APIKey string `json:"api_key"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return &exitError{code: exitServer, msg: "the apps list is not JSON"}
	}
	for _, a := range list.Apps {
		if a.ID == r.app || a.Name == r.app || a.APIKey == r.app {
			r.apiKey = a.APIKey
			return nil
		}
	}
	return &exitError{code: exitNotFound, msg: "no app " + r.app + " that this token can open"}
}

func (r *remote) send(ctx context.Context, q request) (int, []byte, error) {
	var rd io.Reader
	if q.Body != nil {
		rd = bytes.NewReader(q.Body)
	}
	req, err := http.NewRequestWithContext(ctx, q.Method, q.URL, rd)
	if err != nil {
		return 0, nil, usageErr("%v", err)
	}
	req.Header.Set("Authorization", "Bearer "+r.ctx.Token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "parley-cli/"+app.Version)
	if q.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if q.needApp && r.apiKey != "" {
		req.Header.Set("Parley-Api-Key", r.apiKey)
	}
	res, err := r.http.Do(req)
	if err != nil {
		return 0, nil, &exitError{code: exitServer, msg: "the server cannot be reached: " + err.Error()}
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, nil, &exitError{code: exitServer, msg: "read the answer: " + err.Error()}
	}
	return res.StatusCode, body, nil
}

// statusExit maps an HTTP status to an exit code.
func statusExit(status int) int {
	switch {
	case status < 400:
		return exitOK
	case status == http.StatusNotFound:
		return exitNotFound
	case status == http.StatusConflict || status == http.StatusPreconditionFailed:
		return exitConflict
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return exitPermission
	case status >= 500:
		return exitServer
	}
	return exitUsage
}

// problemExit turns an error answer into an exit error. With asJSON the problem goes to stdout as it came.
func problemExit(status int, body []byte, asJSON bool) error {
	code := statusExit(status)
	if asJSON {
		_, _ = os.Stdout.Write(body)
		if len(body) > 0 && body[len(body)-1] != '\n' {
			fmt.Println()
		}
		return &exitError{code: code}
	}
	var p struct {
		Detail     string `json:"detail"`
		Code       string `json:"code"`
		Field      string `json:"field"`
		NextAction string `json:"next_action"`
	}
	msg := fmt.Sprintf("HTTP %d", status)
	if json.Unmarshal(body, &p) == nil && (p.Detail != "" || p.Code != "") {
		msg = p.Detail + " (" + p.Code + ")"
		if p.Field != "" {
			msg += " field " + p.Field
		}
		if p.NextAction != "" {
			msg += "\nnext: " + p.NextAction
		}
	}
	return &exitError{code: code, msg: msg}
}

// do runs a request: with --dry-run it prints the request and sends nothing. needApp adds the app's API key.
func (r *remote) do(ctx context.Context, o *opts, q request, write bool) ([]byte, error) {
	if q.needApp {
		if err := r.resolveApp(ctx); err != nil {
			return nil, err
		}
		q.AppKey = r.apiKey != ""
	}
	if write && o.bools["dry-run"] {
		out, _ := json.MarshalIndent(map[string]any{"dry_run": true, "request": q}, "", "  ")
		fmt.Println(string(out))
		return nil, nil
	}
	status, body, err := r.send(ctx, q)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, problemExit(status, body, o.bools["json"])
	}
	return body, nil
}

// confirm asks before a delete on a terminal. With --yes it goes on; on a non-terminal it refuses and never waits.
func confirm(o *opts, what string) error {
	if o.bools["yes"] || o.bools["dry-run"] {
		return nil
	}
	if fi, err := os.Stdin.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return usageErr("%s needs --yes when stdin is not a terminal", what)
	}
	fmt.Fprintf(os.Stderr, "%s? Type yes to go on: ", what)
	var answer string
	_, _ = fmt.Fscanln(os.Stdin, &answer)
	if answer != "yes" {
		return usageErr("stopped")
	}
	return nil
}

// print writes an answer: raw JSON with --json, otherwise a short text form.
func print(o *opts, body []byte) {
	if len(body) == 0 {
		if !o.bools["json"] {
			fmt.Println("done")
		}
		return
	}
	if o.bools["json"] {
		_, _ = os.Stdout.Write(body)
		if body[len(body)-1] != '\n' {
			fmt.Println()
		}
		return
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		_, _ = os.Stdout.Write(body)
		return
	}
	printText(v)
}

// printText shows a list as one line per item and an object as key: value lines.
func printText(v any) {
	obj, ok := v.(map[string]any)
	if !ok {
		out, _ := json.MarshalIndent(v, "", "  ")
		fmt.Println(string(out))
		return
	}
	delete(obj, "$schema")
	if len(obj) == 1 {
		for _, inner := range obj {
			if list, ok := inner.([]any); ok {
				for _, it := range list {
					fmt.Println(summary(it))
				}
				if len(list) == 0 {
					fmt.Println("(none)")
				}
				return
			}
		}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch val := obj[k].(type) {
		case map[string]any, []any:
			raw, _ := json.Marshal(val)
			fmt.Printf("%s: %s\n", k, raw)
		default:
			fmt.Printf("%s: %v\n", k, val)
		}
	}
}

func summary(it any) string {
	obj, ok := it.(map[string]any)
	if !ok {
		return fmt.Sprint(it)
	}
	var parts []string
	for _, k := range []string{"id", "cid", "name", "url", "status", "kind", "role", "created_at"} {
		if v, ok := obj[k]; ok && v != nil && v != "" {
			parts = append(parts, fmt.Sprint(v))
		}
	}
	return strings.Join(parts, "  ")
}

// login stores a context after it checks the token against the server.
func login(ctx context.Context, args []string) error {
	o, err := parseOpts(args, "token", "token-file")
	if err != nil {
		return err
	}
	if len(o.pos) != 1 {
		return usageErr("usage: parley login <url> --token <pk_...> | --token-file <path> | --token - [--context name] [--app app]")
	}
	base := strings.TrimRight(o.pos[0], "/")
	if u, err := url.Parse(base); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return usageErr("the URL must be http(s)://host[:port]")
	}
	tok := o.flags["token"]
	switch {
	case tok == "-":
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		if err != nil {
			return err
		}
		tok = strings.TrimSpace(string(raw))
	case o.flags["token-file"] != "":
		raw, err := os.ReadFile(o.flags["token-file"])
		if err != nil {
			return usageErr("read --token-file: %v", err)
		}
		tok = strings.TrimSpace(string(raw))
	case tok == "":
		return deviceLogin(ctx, o, base)
	}
	return saveLogin(ctx, o, base, tok)
}

func saveLogin(ctx context.Context, o *opts, base, tok string) error {
	r := &remote{ctx: &cliContext{URL: base, Token: tok}, http: &http.Client{Timeout: 30 * time.Second}}
	status, body, err := r.send(ctx, request{Method: http.MethodGet, URL: base + "/v1/account"})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return problemExit(status, body, o.bools["json"])
	}
	var acct struct {
		Email         string `json:"email"`
		InstanceAdmin bool   `json:"instance_admin"`
	}
	_ = json.Unmarshal(body, &acct)
	cfg, path, err := loadConfig()
	if err != nil {
		return err
	}
	name := o.context
	if name == "" {
		u, _ := url.Parse(base)
		name = u.Host
	}
	cfg.Contexts[name] = &cliContext{URL: base, Token: tok, App: o.flags["app"]}
	cfg.Current = name
	if err := cfg.save(path); err != nil {
		return err
	}
	if o.bools["json"] {
		out, _ := json.Marshal(map[string]any{"context": name, "url": base, "as": acct.Email, "instance_admin": acct.InstanceAdmin})
		fmt.Println(string(out))
		return nil
	}
	fmt.Printf("logged in to %s as %s; context %s\n", base, acct.Email, name)
	return nil
}

func logout(_ context.Context, args []string) error {
	o, err := parseOpts(args)
	if err != nil {
		return err
	}
	cfg, path, err := loadConfig()
	if err != nil {
		return err
	}
	name := o.context
	if name == "" {
		name = cfg.Current
	}
	if _, ok := cfg.Contexts[name]; !ok {
		return &exitError{code: exitNotFound, msg: "no context " + name}
	}
	delete(cfg.Contexts, name)
	if cfg.Current == name {
		cfg.Current = ""
	}
	return cfg.save(path)
}

func contextCmd(_ context.Context, args []string) error {
	o, err := parseOpts(args)
	if err != nil {
		return err
	}
	cfg, path, err := loadConfig()
	if err != nil {
		return err
	}
	if len(o.pos) == 0 || o.pos[0] == "list" {
		type row struct {
			Name    string `json:"name"`
			URL     string `json:"url"`
			App     string `json:"app,omitempty"`
			Current bool   `json:"current"`
		}
		rows := []row{}
		for name, c := range cfg.Contexts {
			rows = append(rows, row{name, c.URL, c.App, name == cfg.Current})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
		if o.bools["json"] {
			out, _ := json.Marshal(map[string]any{"contexts": rows})
			fmt.Println(string(out))
			return nil
		}
		for _, r := range rows {
			mark := " "
			if r.Current {
				mark = "*"
			}
			fmt.Printf("%s %s  %s  %s\n", mark, r.Name, r.URL, r.App)
		}
		return nil
	}
	if o.pos[0] != "use" || len(o.pos) != 2 {
		return usageErr("usage: parley context [list] | use <name> [--app app]")
	}
	c, ok := cfg.Contexts[o.pos[1]]
	if !ok {
		return &exitError{code: exitNotFound, msg: "no context " + o.pos[1]}
	}
	cfg.Current = o.pos[1]
	if a, ok := o.flags["app"]; ok {
		c.App = a
	}
	return cfg.save(path)
}

// apiCmd calls any route: parley api <METHOD> <path> [--data ...].
func apiCmd(ctx context.Context, args []string) error {
	o, err := parseOpts(args)
	if err != nil {
		return err
	}
	if len(o.pos) != 2 || !strings.HasPrefix(o.pos[1], "/") {
		return usageErr("usage: parley api <METHOD> </path> [--data <json>|@file|-] [--app app] [--dry-run]")
	}
	r, err := openRemote(o)
	if err != nil {
		return err
	}
	b, err := o.body()
	if err != nil {
		return err
	}
	method := strings.ToUpper(o.pos[0])
	q := request{Method: method, URL: r.ctx.URL + o.pos[1], Body: b, needApp: r.app != ""}
	body, err := r.do(ctx, o, q, method != http.MethodGet && method != http.MethodHead)
	if err != nil || (o.bools["dry-run"] && method != http.MethodGet) {
		return err
	}
	// parley api prints the answer as the server sent it.
	_, _ = os.Stdout.Write(body)
	if len(body) > 0 && body[len(body)-1] != '\n' {
		fmt.Println()
	}
	return nil
}

// resource is one resource command: its verbs map to routes. {id} is the first positional argument.
type resource struct {
	verbs   map[string]route
	needApp bool
}

type route struct {
	method, path string
}

var resources = map[string]resource{
	"apps": {verbs: map[string]route{"list": {"GET", "/v1/apps"}, "get": {"GET", "/v1/apps/{id}"},
		"create": {"POST", "/v1/apps"}, "update": {"PATCH", "/v1/apps/{id}"}}},
	"channel-types": {needApp: true, verbs: map[string]route{"list": {"GET", "/v1/channel-types"}, "get": {"GET", "/v1/channel-types/{id}"},
		"create": {"POST", "/v1/channel-types"}, "update": {"PUT", "/v1/channel-types/{id}"}, "delete": {"DELETE", "/v1/channel-types/{id}"}}},
	"policies": {needApp: true, verbs: map[string]route{"list": {"GET", "/v1/policy-templates"}, "get": {"GET", "/v1/policy-templates/{id}"},
		"create": {"POST", "/v1/policy-templates"}, "update": {"POST", "/v1/policy-templates/{id}/versions"}}},
	"webhooks": {needApp: true, verbs: map[string]route{"list": {"GET", "/v1/webhooks"}, "get": {"GET", "/v1/webhooks/{id}"},
		"create": {"POST", "/v1/webhooks"}, "update": {"PATCH", "/v1/webhooks/{id}"}, "delete": {"DELETE", "/v1/webhooks/{id}"}}},
	"users": {needApp: true, verbs: map[string]route{"get": {"GET", "/v1/users/{id}"}, "create": {"POST", "/v1/users"},
		"update": {"PATCH", "/v1/users/{id}"}, "delete": {"DELETE", "/v1/users/{id}"}}},
	"channels": {needApp: true, verbs: map[string]route{"list": {"GET", "/v1/channels"}, "get": {"GET", "/v1/channels/{cid}"},
		"create": {"POST", "/v1/channels"}, "update": {"PATCH", "/v1/channels/{cid}"}, "delete": {"DELETE", "/v1/channels/{cid}"}}},
	"tokens": {verbs: map[string]route{"list": {"GET", "/v1/tokens"}, "create": {"POST", "/v1/tokens"}, "delete": {"DELETE", "/v1/tokens/{id}"}}},
	"deliveries": {needApp: true, verbs: map[string]route{"list": {"GET", "/v1/webhooks/{id}/deliveries"},
		"resend": {"POST", "/v1/webhooks/{id}/deliveries/{id2}/resend"}}},
	// audit list reads the app's audit log; --instance reads the instance rows. audit purge is a server command.
	"audit": {needApp: true, verbs: map[string]route{"list": {"GET", "/v1/audit"}}},
	// usage list reads the app's usage per day; --instance prints every app as NDJSON.
	"usage": {needApp: true, verbs: map[string]route{"list": {"GET", "/v1/usage"}}},
	// telemetry get shows the state and the complete report; telemetry send sends the report now.
	"telemetry": {verbs: map[string]route{"get": {"GET", "/v1/admin/telemetry"}, "send": {"POST", "/v1/admin/telemetry/send"}}},
}

// resourceUsage lists the resource commands for the help text.
func resourceUsage(only ...string) []string {
	names := only
	if len(names) == 0 {
		for n := range resources {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var out []string
	for _, n := range names {
		verbs := make([]string, 0)
		for v := range resources[n].verbs {
			verbs = append(verbs, v)
		}
		sort.Strings(verbs)
		line := fmt.Sprintf("%s <%s> [id] [--data <json>|@file|-] [--query <k=v&...>] [--app app] [--json] [--dry-run] [--yes]", n, strings.Join(verbs, "|"))
		if n == "usage" {
			line = "usage list [--query from=YYYY-MM-DD&to=YYYY-MM-DD] [--instance (NDJSON of every app)] [--app app] [--json]"
		}
		if n == "telemetry" {
			line = "telemetry <get|send> [--json]"
		}
		if n == "audit" {
			line = "audit list [--query action=...&target=...&actor=...&before=...] [--instance] [--app app] [--json] | audit purge --app <id> --before <date> (owner connection)"
		}
		out = append(out, line)
	}
	return out
}

func resourceCmd(name string) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		if name == "audit" && len(args) > 0 && args[0] == "purge" {
			return auditPurge(ctx, args[1:])
		}
		res := resources[name]
		o, err := parseOpts(args)
		if err != nil {
			return err
		}
		if len(o.pos) == 0 {
			return usageErr("usage: parley %s", resourceUsage(name)[0])
		}
		verb := o.pos[0]
		rt, ok := res.verbs[verb]
		if name == "deliveries" && verb == "list" && o.bools["dead"] {
			rt, ok = route{"GET", "/v1/admin/deliveries/dead"}, true
		}
		if name == "audit" && verb == "list" && o.bools["instance"] {
			rt, ok, res.needApp = route{"GET", "/v1/admin/audit"}, true, false
		}
		if name == "usage" && verb == "list" && o.bools["instance"] {
			rt, ok, res.needApp = route{"GET", "/v1/admin/usage"}, true, false
		}
		if !ok {
			return usageErr("parley %s has no %s", name, verb)
		}
		path := rt.path
		ids := o.pos[1:]
		for _, ph := range []string{"{id}", "{cid}", "{id2}"} {
			if !strings.Contains(path, ph) {
				continue
			}
			if len(ids) == 0 {
				return usageErr("parley %s %s needs an ID", name, verb)
			}
			v := url.PathEscape(ids[0])
			if ph == "{cid}" {
				typ, id, ok := strings.Cut(ids[0], ":")
				if !ok {
					return usageErr("a channel is <type>:<id>")
				}
				v = url.PathEscape(typ) + "/" + url.PathEscape(id)
			}
			path, ids = strings.Replace(path, ph, v, 1), ids[1:]
		}
		if len(ids) > 0 {
			return usageErr("unexpected argument %q", ids[0])
		}
		if q, ok := o.flags["query"]; ok {
			if _, err := url.ParseQuery(q); err != nil {
				return usageErr("--query must be a URL query such as action=user.banned&limit=20")
			}
			path += "?" + q
		}
		b, err := o.body()
		if err != nil {
			return err
		}
		write := rt.method != http.MethodGet
		if (verb == "create" || verb == "update") && b == nil {
			return usageErr("parley %s %s needs --data", name, verb)
		}
		if rt.method == http.MethodDelete {
			if err := confirm(o, "delete "+strings.Join(o.pos[1:], " ")); err != nil {
				return err
			}
		}
		r, err := openRemote(o)
		if err != nil {
			return err
		}
		body, err := r.do(ctx, o, request{Method: rt.method, URL: r.ctx.URL + path, Body: b, needApp: res.needApp}, write)
		if err != nil || (write && o.bools["dry-run"]) {
			return err
		}
		if len(body) == 0 && !write {
			return nil // an empty read, such as NDJSON with no rows, prints nothing
		}
		print(o, body)
		return nil
	}
}

// deviceLogin runs the device authorization flow: it prints a code, a person approves it in the dashboard, and the
// CLI polls until it gets the access token (RFC 8628).
func deviceLogin(ctx context.Context, o *opts, base string) error {
	host, _ := os.Hostname()
	r := &remote{ctx: &cliContext{URL: base}, http: &http.Client{Timeout: 30 * time.Second}}
	raw, _ := json.Marshal(map[string]string{"client_name": "parley CLI on " + host})
	status, body, err := r.sendPublic(ctx, http.MethodPost, base+"/v1/device/code", raw)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return problemExit(status, body, o.bools["json"])
	}
	var dc struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}
	if err := json.Unmarshal(body, &dc); err != nil {
		return &exitError{code: exitServer, msg: "the device code answer is not JSON"}
	}
	fmt.Fprintf(os.Stderr, "Open %s in a browser where you are signed in to the dashboard,\nand approve the code %s.\n", dc.VerificationURIComplete, dc.UserCode)
	interval := time.Duration(dc.Interval) * time.Second
	deadline := time.Now().Add(time.Duration(dc.ExpiresIn) * time.Second)
	poll, _ := json.Marshal(map[string]string{"device_code": dc.DeviceCode})
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
		status, body, err := r.sendPublic(ctx, http.MethodPost, base+"/v1/device/token", poll)
		if err != nil {
			return err
		}
		if status == http.StatusOK {
			var tok struct {
				AccessToken string `json:"access_token"`
			}
			if err := json.Unmarshal(body, &tok); err != nil || tok.AccessToken == "" {
				return &exitError{code: exitServer, msg: "the token answer is not JSON"}
			}
			return saveLogin(ctx, o, base, tok.AccessToken)
		}
		var p struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(body, &p)
		switch p.Code {
		case "authorization_pending":
		case "slow_down":
			interval += 5 * time.Second
		default:
			return problemExit(status, body, o.bools["json"])
		}
	}
	return &exitError{code: exitPermission, msg: "the code expired before approval; run parley login again"}
}

func (r *remote) sendPublic(ctx context.Context, method, u string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return 0, nil, usageErr("%v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "parley-cli/"+app.Version)
	res, err := r.http.Do(req)
	if err != nil {
		return 0, nil, &exitError{code: exitServer, msg: "the server cannot be reached: " + err.Error()}
	}
	defer func() { _ = res.Body.Close() }()
	out, err := io.ReadAll(res.Body)
	return res.StatusCode, out, err
}
