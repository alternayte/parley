// Package mcp is Parley's MCP server (§15.5): the same tools over Streamable HTTP at /mcp and over stdio through
// `parley mcp`. Every tool works through the management API with the caller's access token, so the token's scopes,
// the API's rules and the audit log apply to each call.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Doer sends one API request with the caller's token. appKey, when not empty, names the app (Parley-Api-Key).
type Doer func(ctx context.Context, method, path, appKey string, body []byte) (status int, answer []byte, err error)

// Tools builds the tool set on a Doer.
type Tools struct {
	Do      Doer
	Version string

	mu  sync.Mutex
	ops []operation
}

type operation struct {
	ID      string `json:"operation_id"`
	Method  string `json:"method"`
	Path    string `json:"path"`
	Summary string `json:"summary"`
}

// Destructive operations need confirm: true and one of these scopes (§15.5): they delete data, rotate keys, change
// a stage, set or release a legal hold, or erase a user.
var destructive = map[string]string{
	"addAppSecret": "admin", "revokeAppSecret": "admin", "revokeAppTokens": "admin", "moveChannelStage": "admin",
	"setChannelLegalHold": "records", "releaseChannelLegalHold": "records", "setUserLegalHold": "records",
	"releaseUserLegalHold": "records", "deleteUser": "records", "truncateChannel": "admin",
}

func needsConfirm(op operation) (string, bool) {
	if sc, ok := destructive[op.ID]; ok {
		return sc, true
	}
	if op.Method == http.MethodDelete {
		return "admin", true
	}
	return "", false
}

// Server returns an MCP server with Parley's tools.
func (t *Tools) Server() *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "parley", Version: t.Version}, &sdk.ServerOptions{
		Instructions: "Parley management API. Use search_api to find an operation, then call_api. Writes that delete data, rotate keys, " +
			"change a stage, set or release a legal hold or erase a user return a plan unless confirm is true.",
	})
	sdk.AddTool(s, &sdk.Tool{Name: "search_api", Description: "Find API operations by words; returns short signatures."}, t.searchAPI)
	sdk.AddTool(s, &sdk.Tool{Name: "call_api", Description: "Call one API operation by ID with JSON input."}, t.callAPI)
	sdk.AddTool(s, &sdk.Tool{Name: "plan_config", Description: "List what a parley.yaml configuration (as JSON) would change."}, t.planConfig)
	sdk.AddTool(s, &sdk.Tool{Name: "apply_config", Description: "Apply a parley.yaml configuration (as JSON) in one transaction; without confirm it returns the plan only."}, t.applyConfig)
	sdk.AddTool(s, &sdk.Tool{Name: "validate_policy", Description: "Check a disclosure policy definition and list every problem."}, t.validatePolicy)
	sdk.AddTool(s, &sdk.Tool{Name: "preview_policy", Description: "Render a channel and its history as one member sees it; the view is audited."}, t.previewPolicy)
	sdk.AddTool(s, &sdk.Tool{Name: "deliveries", Description: "List the deliveries of a webhook, or the dead deliveries of the instance; resend one with confirm."}, t.deliveries)
	sdk.AddTool(s, &sdk.Tool{Name: "doctor", Description: "Report the version, migrations and the health of every dependency of the instance."}, t.doctor)
	sdk.AddTool(s, &sdk.Tool{Name: "usage", Description: "Read usage per UTC day: monthly active users, peak connections, messages and stored bytes, for an app or for every app."}, t.usage)
	sdk.AddTool(s, &sdk.Tool{Name: "audit_query", Description: "List audit rows of an app (or of the instance), newest first, filtered by action, target, actor and time."}, t.auditQuery)
	return s
}

// ToolNames lists the tools in order, for the stdio and HTTP checks.
var ToolNames = []string{"apply_config", "audit_query", "call_api", "deliveries", "doctor", "plan_config", "preview_policy", "search_api", "usage", "validate_policy"}

func text(v any) *sdk.CallToolResult {
	b, _ := json.MarshalIndent(v, "", "  ")
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(b)}}}
}

func failure(msg string) *sdk.CallToolResult {
	return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: msg}}}
}

// answer turns an API answer into a tool result; an error answer is a tool error with the problem.
func answer(status int, body []byte) *sdk.CallToolResult {
	var v any
	if json.Unmarshal(body, &v) != nil {
		v = string(body)
	}
	r := text(map[string]any{"status": status, "body": v})
	r.IsError = status >= 400
	return r
}

func (t *Tools) operations(ctx context.Context) ([]operation, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ops != nil {
		return t.ops, nil
	}
	status, raw, err := t.Do(ctx, http.MethodGet, "/v1/openapi.json", "", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("read the OpenAPI document: HTTP %d", status)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Summary     string `json:"summary"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("read the OpenAPI document: %w", err)
	}
	for path, ops := range doc.Paths {
		for method, o := range ops {
			if o.OperationID == "" || strings.HasPrefix(path, "/auth/") {
				continue
			}
			t.ops = append(t.ops, operation{ID: o.OperationID, Method: strings.ToUpper(method), Path: path, Summary: o.Summary})
		}
	}
	sort.Slice(t.ops, func(i, j int) bool { return t.ops[i].ID < t.ops[j].ID })
	return t.ops, nil
}

type searchIn struct {
	Query string `json:"query" jsonschema:"words to find, for example webhook create"`
}

func (t *Tools) searchAPI(ctx context.Context, _ *sdk.CallToolRequest, in searchIn) (*sdk.CallToolResult, any, error) {
	ops, err := t.operations(ctx)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	words := strings.Fields(strings.ToLower(in.Query))
	type hit struct {
		op    operation
		score int
	}
	var hits []hit
	for _, op := range ops {
		hay := strings.ToLower(op.ID + " " + op.Path + " " + op.Summary + " " + op.Method)
		score := 0
		for _, w := range words {
			if strings.Contains(hay, w) {
				score++
			}
		}
		if score > 0 && score == len(words) || len(words) > 2 && score >= len(words)-1 {
			hits = append(hits, hit{op, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	out := []string{}
	for i, h := range hits {
		if i == 20 {
			break
		}
		line := fmt.Sprintf("%s  %s %s  %s", h.op.ID, h.op.Method, h.op.Path, h.op.Summary)
		if sc, ok := needsConfirm(h.op); ok {
			line += fmt.Sprintf("  [needs confirm and the %s scope]", sc)
		}
		out = append(out, line)
	}
	return text(map[string]any{"operations": out}), nil, nil
}

type callIn struct {
	OperationID string            `json:"operation_id"`
	PathParams  map[string]string `json:"path_params,omitempty" jsonschema:"values for {name} parts of the path"`
	Query       map[string]string `json:"query,omitempty"`
	Body        any               `json:"body,omitempty"`
	App         string            `json:"app,omitempty" jsonschema:"app ID, name or API key; needed for app routes with an instance token"`
	Confirm     bool              `json:"confirm,omitempty" jsonschema:"true runs a destructive write; false returns its plan"`
}

func (t *Tools) callAPI(ctx context.Context, _ *sdk.CallToolRequest, in callIn) (*sdk.CallToolResult, any, error) {
	ops, err := t.operations(ctx)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	i := slices.IndexFunc(ops, func(o operation) bool { return o.ID == in.OperationID })
	if i < 0 {
		return failure("no operation " + in.OperationID + "; use search_api"), nil, nil
	}
	op := ops[i]
	path := op.Path
	for k, v := range in.PathParams {
		path = strings.ReplaceAll(path, "{"+k+"}", url.PathEscape(v))
	}
	if strings.Contains(path, "{") {
		return failure("path_params lacks a value for " + path), nil, nil
	}
	if len(in.Query) > 0 {
		q := url.Values{}
		for k, v := range in.Query {
			q.Set(k, v)
		}
		path += "?" + q.Encode()
	}
	var body []byte
	if in.Body != nil {
		body, _ = json.Marshal(in.Body)
	}
	if scope, ok := needsConfirm(op); ok {
		scopes, err := t.scopes(ctx)
		if err != nil {
			return failure(err.Error()), nil, nil
		}
		if !slices.Contains(scopes, scope) {
			return failure(fmt.Sprintf("%s deletes or changes protected data: it needs a token with the %s scope", op.ID, scope)), nil, nil
		}
		if !in.Confirm {
			return text(map[string]any{"plan": map[string]any{"operation_id": op.ID, "method": op.Method, "path": path, "body": in.Body},
				"note": "nothing changed; call again with confirm: true to run it"}), nil, nil
		}
	}
	key, err := t.appKey(ctx, in.App)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	status, raw, err := t.Do(ctx, op.Method, path, key, body)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	return answer(status, raw), nil, nil
}

// scopes are the scopes of the caller's token, from GET /v1/account.
func (t *Tools) scopes(ctx context.Context) ([]string, error) {
	status, raw, err := t.Do(ctx, http.MethodGet, "/v1/account", "", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("read the token: HTTP %d", status)
	}
	var acct struct {
		Scopes []string `json:"scopes"`
	}
	_ = json.Unmarshal(raw, &acct)
	return acct.Scopes, nil
}

// appKey turns an app ID, name or API key into the API key.
func (t *Tools) appKey(ctx context.Context, app string) (string, error) {
	if app == "" {
		return "", nil
	}
	status, raw, err := t.Do(ctx, http.MethodGet, "/v1/apps", "", nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("list apps: HTTP %d", status)
	}
	var list struct {
		Apps []struct {
			ID, Name string
			APIKey   string `json:"api_key"`
		} `json:"apps"`
	}
	_ = json.Unmarshal(raw, &list)
	for _, a := range list.Apps {
		if a.ID == app || a.Name == app || a.APIKey == app {
			return a.APIKey, nil
		}
	}
	return "", fmt.Errorf("no app %s that this token can open", app)
}

type configIn struct {
	Config  map[string]any `json:"config" jsonschema:"the parley.yaml file as JSON"`
	App     string         `json:"app,omitempty"`
	Confirm bool           `json:"confirm,omitempty"`
}

func (t *Tools) config(ctx context.Context, in configIn, route string) (*sdk.CallToolResult, any, error) {
	key, err := t.appKey(ctx, in.App)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	body, _ := json.Marshal(map[string]any{"config": in.Config})
	status, raw, err := t.Do(ctx, http.MethodPost, route, key, body)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	return answer(status, raw), nil, nil
}

func (t *Tools) planConfig(ctx context.Context, _ *sdk.CallToolRequest, in configIn) (*sdk.CallToolResult, any, error) {
	return t.config(ctx, in, "/v1/config/plan")
}

func (t *Tools) applyConfig(ctx context.Context, _ *sdk.CallToolRequest, in configIn) (*sdk.CallToolResult, any, error) {
	if !in.Confirm {
		r, _, err := t.config(ctx, in, "/v1/config/plan")
		if r != nil && !r.IsError {
			r.Content = append(r.Content, &sdk.TextContent{Text: "This is the plan only; nothing changed. Call apply_config with confirm: true to apply it."})
		}
		return r, nil, err
	}
	return t.config(ctx, in, "/v1/config/apply")
}

type policyIn struct {
	Definition map[string]any `json:"definition" jsonschema:"a policy definition: parties, stages, matrix and the rest"`
	App        string         `json:"app,omitempty"`
}

func (t *Tools) validatePolicy(ctx context.Context, _ *sdk.CallToolRequest, in policyIn) (*sdk.CallToolResult, any, error) {
	key, err := t.appKey(ctx, in.App)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	body, _ := json.Marshal(map[string]any{"definition": in.Definition})
	status, raw, err := t.Do(ctx, http.MethodPost, "/v1/policy-templates/validate", key, body)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	return answer(status, raw), nil, nil
}

type previewIn struct {
	CID    string `json:"cid" jsonschema:"the channel, type:id"`
	UserID string `json:"user_id" jsonschema:"the member whose view to render"`
	App    string `json:"app,omitempty"`
}

func (t *Tools) previewPolicy(ctx context.Context, _ *sdk.CallToolRequest, in previewIn) (*sdk.CallToolResult, any, error) {
	typ, id, ok := strings.Cut(in.CID, ":")
	if !ok || in.UserID == "" {
		return failure("give cid as type:id and user_id"), nil, nil
	}
	key, err := t.appKey(ctx, in.App)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	base := "/v1/channels/" + url.PathEscape(typ) + "/" + url.PathEscape(id)
	as := "as_user=" + url.QueryEscape(in.UserID)
	s1, channel, err := t.Do(ctx, http.MethodGet, base+"?"+as, key, nil)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	if s1 >= 400 {
		return answer(s1, channel), nil, nil
	}
	s2, history, err := t.Do(ctx, http.MethodGet, base+"/messages?limit=50&"+as, key, nil)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	if s2 >= 400 {
		return answer(s2, history), nil, nil
	}
	var ch, hist any
	_ = json.Unmarshal(channel, &ch)
	_ = json.Unmarshal(history, &hist)
	return text(map[string]any{"as_user": in.UserID, "channel": ch, "history": hist}), nil, nil
}

type deliveriesIn struct {
	WebhookID  string `json:"webhook_id,omitempty" jsonschema:"list the deliveries of this webhook; without it the dead deliveries of the instance"`
	ResendID   string `json:"resend_delivery_id,omitempty" jsonschema:"resend this delivery of the webhook"`
	App        string `json:"app,omitempty"`
	FailedOnly bool   `json:"failed_only,omitempty"`
	Confirm    bool   `json:"confirm,omitempty"`
}

func (t *Tools) deliveries(ctx context.Context, _ *sdk.CallToolRequest, in deliveriesIn) (*sdk.CallToolResult, any, error) {
	key, err := t.appKey(ctx, in.App)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	if in.WebhookID == "" {
		status, raw, err := t.Do(ctx, http.MethodGet, "/v1/admin/deliveries/dead", "", nil)
		if err != nil {
			return failure(err.Error()), nil, nil
		}
		return answer(status, raw), nil, nil
	}
	base := "/v1/webhooks/" + url.PathEscape(in.WebhookID)
	if in.ResendID != "" {
		path := base + "/deliveries/" + url.PathEscape(in.ResendID) + "/resend"
		if !in.Confirm {
			return text(map[string]any{"plan": map[string]any{"method": "POST", "path": path}, "note": "call again with confirm: true to resend"}), nil, nil
		}
		status, raw, err := t.Do(ctx, http.MethodPost, path, key, nil)
		if err != nil {
			return failure(err.Error()), nil, nil
		}
		return answer(status, raw), nil, nil
	}
	path := base + "/deliveries"
	if in.FailedOnly {
		path += "?status=failed"
	}
	status, raw, err := t.Do(ctx, http.MethodGet, path, key, nil)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	return answer(status, raw), nil, nil
}

type auditIn struct {
	App      string `json:"app,omitempty" jsonschema:"the app; with instance set, leave it out"`
	Instance bool   `json:"instance,omitempty" jsonschema:"list the instance rows instead (needs an instance admin token)"`
	Action   string `json:"action,omitempty" jsonschema:"an action such as user.banned, or a prefix that ends with a dot"`
	Target   string `json:"target,omitempty"`
	Actor    string `json:"actor,omitempty" jsonschema:"an actor kind, or kind:id"`
	From     string `json:"from,omitempty" jsonschema:"RFC 3339 time: rows at or after it"`
	To       string `json:"to,omitempty" jsonschema:"RFC 3339 time: rows before it"`
	Before   int64  `json:"before,omitempty" jsonschema:"cursor: the next value of the previous page"`
	Limit    int    `json:"limit,omitempty"`
}

func (t *Tools) auditQuery(ctx context.Context, _ *sdk.CallToolRequest, in auditIn) (*sdk.CallToolResult, any, error) {
	q := url.Values{}
	for k, v := range map[string]string{"action": in.Action, "target": in.Target, "actor": in.Actor, "from": in.From, "to": in.To} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if in.Before > 0 {
		q.Set("before", strconv.FormatInt(in.Before, 10))
	}
	if in.Limit > 0 {
		q.Set("limit", strconv.Itoa(in.Limit))
	}
	path, key := "/v1/admin/audit", ""
	if !in.Instance {
		var err error
		if key, err = t.appKey(ctx, in.App); err != nil {
			return failure(err.Error()), nil, nil
		}
		path = "/v1/audit"
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	status, raw, err := t.Do(ctx, http.MethodGet, path, key, nil)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	return answer(status, raw), nil, nil
}

func (t *Tools) doctor(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
	status, raw, err := t.Do(ctx, http.MethodGet, "/v1/admin/status", "", nil)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	return answer(status, raw), nil, nil
}

type usageIn struct {
	App      string `json:"app,omitempty" jsonschema:"the app; with instance set, leave it out"`
	Instance bool   `json:"instance,omitempty" jsonschema:"read every app (needs an instance admin token)"`
	From     string `json:"from,omitempty" jsonschema:"the first UTC day, YYYY-MM-DD; default the first day of this month"`
	To       string `json:"to,omitempty" jsonschema:"the last UTC day, YYYY-MM-DD; default today"`
}

func (t *Tools) usage(ctx context.Context, _ *sdk.CallToolRequest, in usageIn) (*sdk.CallToolResult, any, error) {
	q := url.Values{}
	for k, v := range map[string]string{"from": in.From, "to": in.To} {
		if v != "" {
			q.Set(k, v)
		}
	}
	path, key := "/v1/admin/usage", ""
	if !in.Instance {
		var err error
		if key, err = t.appKey(ctx, in.App); err != nil {
			return failure(err.Error()), nil, nil
		}
		path = "/v1/usage"
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	status, raw, err := t.Do(ctx, http.MethodGet, path, key, nil)
	if err != nil {
		return failure(err.Error()), nil, nil
	}
	if in.Instance && status == http.StatusOK {
		days := []json.RawMessage{}
		for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
			if len(line) > 0 {
				days = append(days, line)
			}
		}
		return text(map[string]any{"status": status, "body": map[string]any{"days": days}}), nil, nil
	}
	return answer(status, raw), nil, nil
}
