import { expect, test } from "@playwright/test";
import { spawnSync } from "node:child_process";
import { join } from "node:path";
import { node1, project, root, state } from "../lib/stack";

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

async function sessionCookie(): Promise<string> {
  const { operator } = state();
  const res = await fetch(node1 + "/auth/sign-in/email", {
    method: "POST",
    headers: { Origin: node1, "Content-Type": "application/json" },
    body: JSON.stringify({ email: operator.email, password: operator.password }),
  });
  expect(res.ok).toBe(true);
  return res.headers
    .getSetCookie()
    .map((c) => c.split(";")[0])
    .join("; ");
}

async function createToken(cookie: string, body: Record<string, unknown>): Promise<string> {
  const res = await fetch(node1 + "/v1/tokens", {
    method: "POST",
    headers: { Origin: node1, Cookie: cookie, "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  expect(res.status).toBe(201);
  return ((await res.json()) as { secret: string }).secret;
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
    "channel_types:",
    "  - name: support",
    "    config:",
    "      max_members: 50",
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
