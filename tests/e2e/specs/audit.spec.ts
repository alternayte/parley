import { expect, test } from "@playwright/test";
import { cli, newAdminSession, node1, psql, sign, now, unique, type AppState } from "../lib/stack";

type Call = { cookie?: string; app?: AppState; bearer?: string; body?: unknown };

async function call(method: string, path: string, c: Call): Promise<{ status: number; json: any }> {
  const headers: Record<string, string> = { "Content-Type": "application/json", Origin: node1 };
  if (c.cookie) headers.Cookie = c.cookie;
  if (c.app) headers["Parley-Api-Key"] = c.app.api_key;
  if (c.bearer) headers.Authorization = "Bearer " + c.bearer;
  const res = await fetch(node1 + path, { method, headers, body: c.body === undefined ? undefined : JSON.stringify(c.body) });
  const text = await res.text();
  return { status: res.status, json: text ? JSON.parse(text) : undefined };
}

async function ok(method: string, path: string, c: Call): Promise<any> {
  const r = await call(method, path, c);
  expect(r.status, `${method} ${path}: ${JSON.stringify(r.json)}`).toBeLessThan(300);
  return r.json;
}

async function signInAs(email: string, password: string): Promise<string> {
  const res = await fetch(node1 + "/auth/sign-in/email", {
    method: "POST",
    headers: { Origin: node1, "Content-Type": "application/json" },
    body: JSON.stringify({ email, password }),
  });
  expect(res.ok, `sign-in of ${email}`).toBe(true);
  return res.headers
    .getSetCookie()
    .map((c) => c.split(";")[0])
    .join("; ");
}

test("SCN-CORE-008 each audited change has a row that an auditor filters; the runtime cannot change rows; purge with the owner role", async () => {
  test.setTimeout(180_000);
  const admin = await newAdminSession("audit");
  const created = await ok("POST", "/v1/apps", { cookie: admin, body: { name: unique("audit") } });
  const app: AppState = { id: created.app.id, api_key: created.app.api_key, secret: created.secret };
  const srv = { app, bearer: sign(app.secret, { server: true, iat: now() }) };
  const user = (id: string) => ({ app, bearer: sign(app.secret, { user_id: id, iat: now(), exp: now() + 3600 }) });

  // App, key and setting changes through the dashboard.
  await ok("PATCH", `/v1/apps/${app.id}`, { cookie: admin, body: { name: unique("audit-renamed") } });
  const added = await ok("POST", `/v1/apps/${app.id}/secrets`, { cookie: admin });
  await ok("DELETE", `/v1/apps/${app.id}/secrets/${added.secret.id}`, { cookie: admin });
  await ok("PATCH", `/v1/apps/${app.id}/settings`, { cookie: admin, body: { allowed_origins: ["https://app.acme.test"] } });

  // Channel types, a policy template with a second version, a channel through its stages, a signing and an upgrade.
  await ok("POST", "/v1/users", { ...srv, body: { users: [{ id: "aud-ana" }, { id: "aud-rae" }, { id: "aud-eve" }] } });
  const tpl = await ok("POST", "/v1/policy-templates", { ...srv, body: { name: "blind", preset: "peer_review_double_blind" } });
  const def = (await ok("GET", `/v1/policy-templates/${tpl.id}/versions/1`, srv)).definition;
  await ok("POST", "/v1/channel-types", { ...srv, body: { name: "review", policy_template_id: tpl.id } });
  const type = await ok("GET", "/v1/channel-types/review", srv);
  await ok("PUT", "/v1/channel-types/review", { ...srv, body: { config: { ...type.config, max_members: 40 } } });
  await ok("POST", "/v1/channels", {
    ...srv,
    body: {
      type: "review",
      id: "a1",
      members: [
        { user_id: "aud-ana", party: "author" },
        { user_id: "aud-rae", party: "reviewer" },
        { user_id: "aud-eve", party: "editor" },
      ],
    },
  });
  await ok("POST", `/v1/policy-templates/${tpl.id}/versions`, { ...srv, body: { definition: def } });
  await ok("POST", "/v1/channels/review/a1/policy/upgrade", { ...srv, body: {} });
  await ok("POST", "/v1/channels/review/a1/stage", { ...srv, body: { stage: "decided" } });
  await ok("POST", "/v1/channels/review/a1/sign", user("aud-rae"));
  await ok("POST", "/v1/channels/review/a1/legal-hold", { ...srv, body: { reason: "case" } });
  await ok("DELETE", "/v1/channels/review/a1/legal-hold", { ...srv, body: {} });

  // Webhook, push provider and moderation changes.
  const hook = await ok("POST", "/v1/webhooks", { ...srv, body: { url: "https://fakes:9104/audit" } });
  await ok("PATCH", `/v1/webhooks/${hook.id}`, { ...srv, body: { events: ["message.new"] } });
  await ok("DELETE", `/v1/webhooks/${hook.id}`, srv);
  const provider = await ok("POST", "/v1/push-providers", {
    ...srv,
    body: { kind: "webpush", name: "audit", webpush: { subject: "mailto:push@example.com" } },
  });
  await ok("DELETE", `/v1/push-providers/${provider.id}`, srv);
  await ok("PUT", "/v1/blocklists/words", { ...srv, body: { mode: "word", words: ["darn"] } });
  await ok("POST", "/v1/bans", { ...srv, body: { user_id: "aud-ana", cid: "review:a1", reason: "test" } });
  await ok("DELETE", "/v1/bans?user_id=aud-ana&cid=review:a1", srv);
  const msg = await ok("POST", "/v1/channels/review/a1/messages", { ...user("aud-eve"), body: { text: "flag me" } });
  const flag = await ok("POST", "/v1/flags", { ...user("aud-ana"), body: { message_id: msg.id } });
  await ok("POST", `/v1/flags/${flag.id}/decision`, { ...srv, body: { action: "dismiss" } });

  // A view-as, an export, an erasure and a dashboard role change.
  await ok("GET", "/v1/channels/review/a1?as_user=aud-ana", srv);
  await ok("POST", "/v1/channels/review/a1/export", { ...srv, body: { view: "full" } });
  await ok("DELETE", "/v1/users/aud-eve", srv);
  const auditorEmail = `auditor-${Date.now().toString(36)}@example.com`;
  cli(["admin", "create-user", auditorEmail, "--instance-admin=false"], "auditor e2e password 1\n");
  cli(["admin", "grant", auditorEmail, "app_auditor", "--app", app.id]);

  // The auditor filters the log by each action.
  const auditor = { cookie: await signInAs(auditorEmail, "auditor e2e password 1"), app };
  const actions = [
    "app.renamed",
    "key.secret_added",
    "key.secret_revoked",
    "setting.changed",
    "channel_type.created",
    "channel_type.updated",
    "policy_template.created",
    "policy_template.version_added",
    "channel.policy_upgraded",
    "channel.stage_changed",
    "channel.member_signed",
    "channel.legal_hold_set",
    "channel.legal_hold_released",
    "webhook.create",
    "webhook.update",
    "webhook.delete",
    "push_provider.create",
    "push_provider.delete",
    "blocklist.created",
    "user.banned",
    "user.unbanned",
    "moderation.dismiss",
    "channel.view_as",
    "channel.exported",
    "user.erasure_requested",
    "dashboard_role.granted",
  ];
  for (const action of actions) {
    const page = await ok("GET", `/v1/audit?action=${action}`, auditor);
    expect(page.rows.length, `audit rows of ${action}`).toBeGreaterThan(0);
    for (const row of page.rows) expect(row.action).toBe(action);
  }
  const moderation = await ok("GET", "/v1/audit?action=moderation.", auditor);
  expect(moderation.rows.map((r: { action: string }) => r.action)).toContain("moderation.dismiss");
  const byDashboard = await ok("GET", "/v1/audit?actor=dashboard&limit=200", auditor);
  expect(byDashboard.rows.every((r: { actor_kind: string }) => r.actor_kind === "dashboard")).toBe(true);
  // An auditor reads the log but changes nothing.
  expect((await call("PUT", "/v1/blocklists/other", { ...auditor, body: { mode: "word", words: ["x"] } })).status).toBe(403);

  // The runtime role cannot change or remove audit rows (SI-16).
  for (const sql of [
    `SET ROLE parley_app; SELECT set_config('parley.app_id', '${app.id}', false); UPDATE parley.audit_log SET action = 'x';`,
    `SET ROLE parley_app; SELECT set_config('parley.app_id', '${app.id}', false); DELETE FROM parley.audit_log;`,
  ]) {
    await expect(psql(sql)).rejects.toThrow(/permission denied/);
  }

  // After the app is deleted, parley audit purge with the owner role removes its rows and writes an instance row.
  await ok("PATCH", `/v1/apps/${app.id}`, { cookie: admin, body: { status: "deleted" } });
  const tomorrow = new Date(Date.now() + 86_400_000).toISOString().slice(0, 10);
  expect(cli(["audit", "purge", "--app", app.id, "--before", tomorrow])).toMatch(/^deleted \d+ audit rows/);
  expect(Number(await psql(`SELECT count(*) FROM parley.audit_log WHERE app_id = '${app.id}'`))).toBe(0);
  const purged = await ok("GET", "/v1/admin/audit?action=audit.purged", { cookie: admin });
  expect(purged.rows.some((r: { target: string }) => r.target === `app:${app.id}`)).toBe(true);
});
