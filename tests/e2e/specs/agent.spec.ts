import { expect, test } from "@playwright/test";
import { spawnSync } from "node:child_process";
import { join } from "node:path";
import { createToken, node1, project, psql, root, sessionCookie, state } from "../lib/stack";

interface Run {
  code: number | null;
  out: string;
  err: string;
}

/** Runs the remote CLI inside node 1 with its own config file; stdin is a pipe, never a terminal. */
function remote(config: string, args: string[], input = ""): Run {
  const r = spawnSync(
    "docker",
    [
      "compose",
      "-p",
      project,
      "-f",
      join(root, "deploy/compose.yaml"),
      "-f",
      join(root, "deploy/compose.fakes.yaml"),
      "exec",
      "-T",
      "-e",
      `PARLEY_CLI_CONFIG=${config}`,
      "parley",
      "parley",
      ...args,
    ],
    { input, encoding: "utf8", timeout: 30_000 },
  );
  return { code: r.status, out: r.stdout, err: r.stderr };
}

test("SCN-AGT-003 the remote CLI logs in with a token and has JSON output, dry runs, exit codes and no prompts", async () => {
  const { acme } = state();
  const cookie = await sessionCookie();
  const admin = await createToken(cookie, { name: "e2e-cli", kind: "agent", scopes: ["read", "write", "admin"] });
  const reader = await createToken(cookie, { name: "e2e-reader", kind: "ci", scopes: ["read"], app_id: acme.id });
  const config = `/tmp/parley-cli-${Date.now().toString(36)}.json`;

  const login = remote(config, ["login", "http://localhost:8080", "--token", "-", "--context", "ops", "--app", "acme"], admin + "\n");
  expect(login.code, login.err).toBe(0);
  expect(remote(config, ["login", "http://localhost:8080", "--token", "-", "--context", "reader"], reader).code).toBe(0);

  // --json gives valid JSON.
  const types = remote(config, ["channel-types", "list", "--context", "ops", "--json"]);
  expect(types.code, types.err).toBe(0);
  const parsed = JSON.parse(types.out) as { channel_types: { name: string }[] };
  expect(parsed.channel_types.length).toBeGreaterThan(0);

  // --dry-run prints the request and changes nothing.
  const before = JSON.parse(remote(config, ["webhooks", "list", "--context", "ops", "--json"]).out) as { webhooks: unknown[] };
  const dry = remote(config, ["webhooks", "create", "--context", "ops", "--dry-run", "--data", '{"url":"https://hooks.acme.test/agt"}']);
  expect(dry.code, dry.err).toBe(0);
  const req = JSON.parse(dry.out) as { dry_run: boolean; request: { method: string; url: string; body: { url: string } } };
  expect(req.dry_run).toBe(true);
  expect(req.request.method).toBe("POST");
  expect(req.request.url).toBe("http://localhost:8080/v1/webhooks");
  expect(req.request.body.url).toBe("https://hooks.acme.test/agt");
  expect(dry.out).not.toContain(admin);
  const after = JSON.parse(remote(config, ["webhooks", "list", "--context", "ops", "--json"]).out) as { webhooks: unknown[] };
  expect(after.webhooks.length).toBe(before.webhooks.length);

  // Stable exit codes: 3 not found, 5 permission.
  expect(remote(config, ["channel-types", "get", "no-such-type", "--context", "ops"]).code).toBe(3);
  const denied = remote(config, ["channel-types", "create", "--context", "reader", "--data", '{"name":"from-reader"}']);
  expect(denied.code).toBe(5);
  expect(denied.err).toContain("scope");

  // With stdin not a terminal, a delete without --yes stops at once instead of waiting.
  const started = Date.now();
  const del = remote(config, ["channel-types", "delete", "messaging", "--context", "ops"]);
  expect(del.code).toBe(2);
  expect(del.err).toContain("--yes");
  expect(Date.now() - started).toBeLessThan(20_000);

  // parley api prints what the route answers.
  const api = remote(config, ["api", "GET", "/v1/apps", "--context", "ops"]);
  expect(api.code, api.err).toBe(0);
  const direct = await fetch(node1 + "/v1/apps", { headers: { Authorization: "Bearer " + admin } });
  // $schema links to the host that the request named: inside the container that is localhost:8080.
  const strip = ({ $schema, ...rest }: Record<string, unknown>) => (
    expect(String($schema)).toMatch(/\/v1\/schemas\/AppsOutBody\.json$/),
    rest
  );
  expect(strip(JSON.parse(api.out) as Record<string, unknown>)).toEqual(strip((await direct.json()) as Record<string, unknown>));

  // parley audit list filters the audit log with an audit-scope token; without the scope it exits 5.
  const auditor = await createToken(cookie, { name: "e2e-cli-audit", kind: "ci", scopes: ["read", "audit"], app_id: acme.id });
  expect(remote(config, ["login", "http://localhost:8080", "--token", "-", "--context", "auditor"], auditor).code).toBe(0);
  const rows = remote(config, ["audit", "list", "--context", "auditor", "--json", "--query", "action=token.create&limit=5"]);
  expect(rows.code, rows.err).toBe(0);
  const page = JSON.parse(rows.out) as { rows: { action: string }[] };
  expect(page.rows.length).toBeGreaterThan(0);
  expect(page.rows.every((r) => r.action === "token.create")).toBe(true);
  expect(remote(config, ["audit", "list", "--context", "reader"]).code).toBe(5);

  // parley usage list reads the app's usage per day; --instance prints NDJSON of every app.
  const used = remote(config, ["usage", "list", "--context", "ops", "--json"]);
  expect(used.code, used.err).toBe(0);
  expect(Array.isArray((JSON.parse(used.out) as { days: unknown[] }).days)).toBe(true);
  const all = remote(config, ["usage", "list", "--context", "ops", "--instance"]);
  expect(all.code, all.err).toBe(0);
  for (const line of all.out.split("\n").filter((l) => l.trim() !== "")) {
    expect((JSON.parse(line) as { app_id: string }).app_id).toMatch(/^[0-9a-f-]{36}$/);
  }
});

test("SCN-AGT-004 parley.yaml: plan lists the creates, apply is idempotent, export round-trips, a lowering is refused", async () => {
  const cookie = await sessionCookie();
  const admin = await createToken(cookie, { name: "e2e-config", kind: "ci", scopes: ["read", "write", "admin"] });
  const config = `/tmp/parley-cfg-${Date.now().toString(36)}.json`;
  expect(remote(config, ["login", "http://localhost:8080", "--token", "-"], admin).code).toBe(0);
  const name = `cfg-${Date.now().toString(36)}`;
  const created = remote(config, ["apps", "create", "--json", "--data", JSON.stringify({ name })]);
  expect(created.code, created.err).toBe(0);
  const app = ["--app", name];

  const file = [
    "policy_templates:",
    "  - name: blind",
    "    preset: peer_review_double_blind",
    "blocklists:",
    "  - name: profanity",
    "    words: [darn, heck]",
    "channel_types:",
    "  - name: support",
    "    config:",
    "      max_members: 50",
    "      blocklists: [{ name: profanity, action: mask }]",
    "  - name: papers",
    "    policy_template: blind",
    "webhooks:",
    "  - url: https://hooks.acme.test/config",
    "    events: [message.new]",
    "",
  ].join("\n");

  const plan = remote(config, ["plan", "-f", "-", ...app], file);
  expect(plan.code, plan.err).toBe(0);
  for (const line of [
    "create  policy_template blind",
    "create  blocklist       profanity",
    "create  channel_type    support",
    "create  channel_type    papers",
    "create  webhook",
  ]) {
    expect(plan.out).toContain(line);
  }
  expect(remote(config, ["channel-types", "get", "support", ...app]).code).toBe(3);

  const apply = remote(config, ["apply", "-f", "-", ...app], file);
  expect(apply.code, apply.err).toBe(0);
  expect(apply.out).toContain("secret of https://hooks.acme.test/config (shown once): whsec_");
  expect(remote(config, ["apply", "-f", "-", ...app], file).out.trim()).toBe("no changes");

  const exported = remote(config, ["export", ...app]);
  expect(exported.code, exported.err).toBe(0);
  expect(exported.out).toContain("preset: peer_review_double_blind");
  expect(exported.out).toContain("name: profanity");
  expect(remote(config, ["apply", "-f", "-", ...app], exported.out).out.trim()).toBe("no changes");
  expect(remote(config, ["export", ...app]).out).toBe(exported.out);

  // A live channel at stage review; a file that lowers editor -> author at that stage is refused with the cell.
  expect(
    remote(config, ["users", "create", ...app, "--data", JSON.stringify({ users: [{ id: "cfg-ana" }, { id: "cfg-rae" }] })]).code,
  ).toBe(0);
  const ch = remote(config, [
    "channels",
    "create",
    ...app,
    "--data",
    JSON.stringify({
      type: "papers",
      id: "p1",
      members: [
        { user_id: "cfg-ana", party: "author" },
        { user_id: "cfg-rae", party: "reviewer" },
      ],
    }),
  ]);
  expect(ch.code, ch.err).toBe(0);
  const lowered = file.replace("    preset: peer_review_double_blind", "    preset: peer_review_triple_blind");
  const refused = remote(config, ["apply", "-f", "-", ...app, "--json"], lowered);
  expect(refused.code).toBe(4);
  const problem = JSON.parse(refused.out) as { code: string; detail: string; errors: { location: string; message: string }[] };
  expect(problem.code).toBe("disclosure_would_decrease");
  expect(problem.detail).toContain("papers:p1");
  expect(problem.errors.some((e) => e.location.includes("review") && e.message.includes("author"))).toBe(true);
  expect(remote(config, ["export", ...app]).out).toBe(exported.out);
});

interface ToolResult {
  isError?: boolean;
  content: { type: string; text: string }[];
}

/** Sends one JSON-RPC request to /mcp (stateless Streamable HTTP, JSON answers). */
async function mcp(token: string, method: string, params: Record<string, unknown> = {}): Promise<Response> {
  return fetch(node1 + "/mcp", {
    method: "POST",
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json", Accept: "application/json, text/event-stream" },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method, params }),
  });
}

async function tool(token: string, name: string, args: Record<string, unknown>): Promise<ToolResult & { text: string }> {
  const res = await mcp(token, "tools/call", { name, arguments: args });
  expect(res.status).toBe(200);
  const body = (await res.json()) as { result: ToolResult };
  return { ...body.result, text: body.result.content.map((c) => c.text).join("\n") };
}

const mcpTools = [
  "apply_config",
  "audit_query",
  "call_api",
  "deliveries",
  "doctor",
  "plan_config",
  "preview_policy",
  "search_api",
  "usage",
  "validate_policy",
];

test("SCN-AGT-005 MCP: search and call the API, preview a policy view with an audit row, plan only without confirm, no erase with write", async () => {
  const cookie = await sessionCookie();
  const admin = await createToken(cookie, { name: "e2e-mcp-admin", kind: "ci", scopes: ["read", "write", "admin"] });
  const config = `/tmp/parley-mcp-${Date.now().toString(36)}.json`;
  expect(remote(config, ["login", "http://localhost:8080", "--token", "-"], admin).code).toBe(0);
  const name = `mcp-${Date.now().toString(36)}`;
  const created = remote(config, ["apps", "create", "--json", "--data", JSON.stringify({ name })]);
  expect(created.code, created.err).toBe(0);
  const appID = (JSON.parse(created.out) as { app: { id: string } }).app.id;
  const app = ["--app", name];
  const file = [
    "policy_templates:",
    "  - name: double",
    "    preset: peer_review_double_blind",
    "channel_types:",
    "  - name: review",
    "    policy_template: double",
    "",
  ].join("\n");
  expect(remote(config, ["apply", "-f", "-", ...app], file).code).toBe(0);
  const users = {
    users: [
      { id: "ana", name: "Ana Author" },
      { id: "rae", name: "Rae Reviewer" },
      { id: "eli", name: "Eli Editor" },
    ],
  };
  expect(remote(config, ["users", "create", ...app, "--data", JSON.stringify(users)]).code).toBe(0);
  const members = [
    { user_id: "ana", party: "author" },
    { user_id: "rae", party: "reviewer" },
    { user_id: "eli", party: "editor" },
  ];
  const ch = remote(config, ["channels", "create", ...app, "--data", JSON.stringify({ type: "review", id: "m1", members })]);
  expect(ch.code, ch.err).toBe(0);

  const write = await createToken(cookie, { name: "e2e-mcp-write", kind: "agent", scopes: ["read", "write"], app_id: appID });
  expect((await fetch(node1 + "/mcp", { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" })).status).toBe(401);

  const list = (await (await mcp(write, "tools/list")).json()) as { result: { tools: { name: string }[] } };
  expect(list.result.tools.map((t) => t.name).sort()).toEqual(mcpTools);

  const found = await tool(write, "search_api", { query: "webhook" });
  expect(found.text).toContain("createWebhook");
  expect(found.text).toContain("listWebhookDeliveries");

  const hook = await tool(write, "call_api", { operation_id: "createWebhook", body: { url: "https://hooks.acme.test/mcp" } });
  expect(hook.isError ?? false, hook.text).toBe(false);
  expect(hook.text).toContain('"status": 201');

  const view = await tool(write, "preview_policy", { cid: "review:m1", user_id: "ana" });
  expect(view.isError ?? false, view.text).toBe(false);
  expect(view.text).toContain('"as_user": "ana"');
  expect(view.text).not.toContain("Rae Reviewer");
  const audited = await psql(
    `SELECT count(*) FROM parley.audit_log WHERE app_id = '${appID}' AND action = 'channel.view_as' AND target = 'review:m1' AND actor_kind = 'token'`,
  );
  expect(Number(audited)).toBeGreaterThan(0);
  // audit_query needs the audit scope.
  const noScope = await tool(write, "audit_query", { action: "channel.view_as" });
  expect(noScope.isError).toBe(true);
  expect(noScope.text).toContain('"status": 403');
  const auditToken = await createToken(cookie, { name: "e2e-mcp-audit", kind: "agent", scopes: ["audit"], app_id: appID });
  const viewRows = await tool(auditToken, "audit_query", { action: "channel.view_as", actor: "token" });
  expect(viewRows.isError ?? false, viewRows.text).toBe(false);
  expect(viewRows.text).toContain('"target": "review:m1"');

  const used = await tool(write, "usage", {});
  expect(used.isError ?? false, used.text).toBe(false);
  expect(used.text).toContain('"days"');

  const plan = await tool(write, "apply_config", { config: { channel_types: [{ name: "support" }] } });
  expect(plan.isError ?? false, plan.text).toBe(false);
  expect(plan.text).toContain('"action": "create"');
  expect(plan.text).toContain("nothing changed");
  const support = await tool(write, "call_api", { operation_id: "getChannelType", path_params: { name: "support" } });
  expect(support.text).toContain('"status": 404');

  const erase = await tool(write, "call_api", { operation_id: "deleteUser", path_params: { user_id: "rae" }, confirm: true });
  expect(erase.isError).toBe(true);
  expect(erase.text).toContain("records scope");
  const rae = await tool(write, "call_api", { operation_id: "getUser", path_params: { user_id: "rae" } });
  expect(rae.text).toContain('"status": 200');

  // parley mcp over stdio with the CLI login lists the same tools.
  const stdioConfig = `/tmp/parley-mcp-stdio-${Date.now().toString(36)}.json`;
  expect(remote(stdioConfig, ["login", "http://localhost:8080", "--token", "-"], write).code).toBe(0);
  const lines = [
    {
      jsonrpc: "2.0",
      id: 1,
      method: "initialize",
      params: { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "e2e", version: "1" } },
    },
    { jsonrpc: "2.0", method: "notifications/initialized" },
    { jsonrpc: "2.0", id: 2, method: "tools/list" },
  ]
    .map((l) => JSON.stringify(l))
    .join("\n");
  // An MCP client keeps stdin open while it waits for answers; the shell does the same here before EOF.
  const r = spawnSync(
    "docker",
    [
      "compose",
      "-p",
      project,
      "-f",
      join(root, "deploy/compose.yaml"),
      "-f",
      join(root, "deploy/compose.fakes.yaml"),
      "exec",
      "-T",
      "-e",
      `PARLEY_CLI_CONFIG=${stdioConfig}`,
      "parley",
      "sh",
      "-c",
      "(cat; sleep 2) | parley mcp",
    ],
    { input: lines + "\n", encoding: "utf8", timeout: 30_000 },
  );
  const stdio = { out: r.stdout, err: r.stderr };
  const answer = stdio.out
    .split("\n")
    .filter(Boolean)
    .map((l) => JSON.parse(l) as { id?: number; result?: { tools?: { name: string }[] } })
    .find((m) => m.id === 2);
  expect(answer?.result?.tools?.map((t) => t.name).sort(), stdio.err).toEqual(mcpTools);
});
