import { expect, test } from "@playwright/test";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { cli, compose, createToken, node1, people, project, root, newAdminSession, server, state, userToken } from "../lib/stack";

// Both tests use the second stack: they run one after the other.
test.describe.configure({ mode: "serial" });

interface Check {
  name: string;
  pass: boolean;
  reason?: string;
}

interface Diagnosis {
  pass: boolean;
  version: string;
  checks: Check[];
  migrations_pending: string[];
}

/** Runs docker compose for the second, empty stack that the restore goes into, with its own fakes (no real services). */
function restoreStack(args: string[], env: Record<string, string> = {}): string {
  const files = ["-f", join(root, "deploy/compose.yaml"), "-f", join(root, "deploy/compose.fakes.yaml")];
  return execFileSync("docker", ["compose", "-p", `${project}-restore`, ...files, ...args], {
    encoding: "utf8",
    env: {
      ...process.env,
      PARLEY_PORT: "18180",
      PARLEY_2_PORT: "18190",
      PARLEY_PUBLIC_URL: "http://localhost:18180",
      PARLEY_FAKES_PORT: "19200",
      PARLEY_MAILPIT_PORT: "18125",
      ...env,
    },
    stdio: ["pipe", "pipe", "pipe"],
    timeout: 300_000,
  });
}

test("SCN-AGT-006 doctor --json and /v1/admin/status report every check; upgrade check reads the feed; backup then restore --verify into an empty stack is equal", async () => {
  test.setTimeout(600_000);

  const doctor = JSON.parse(cli(["doctor", "--json"])) as Diagnosis;
  const names = doctor.checks.map((c) => c.name);
  expect(new Set(names).size).toBe(names.length);
  for (const n of [
    "database",
    "database_roles",
    "row_level_security",
    "migrations",
    "queuebox_schema",
    "queuebox",
    "object_store",
    "event_tailer",
    "master_key",
  ]) {
    expect(names).toContain(n);
  }
  expect(doctor.checks.filter((c) => !c.pass)).toEqual([]);
  expect(doctor.migrations_pending).toEqual([]);

  const admin = await createToken(await newAdminSession("restore"), { name: "e2e-operate", kind: "agent", scopes: ["read", "admin"] });
  const res = await fetch(node1 + "/v1/admin/status", { headers: { Authorization: `Bearer ${admin}` } });
  expect(res.status).toBe(200);
  const status = (await res.json()) as Diagnosis;
  expect(status.pass).toBe(true);
  expect(status.checks.map((c) => c.name).sort()).toEqual([...names].sort());

  // upgrade check against a fixture feed: the next release, its migrations and the breaking changes after it.
  const feed = readFileSync(join(root, "tests/e2e/fixtures/releases.json"), "utf8");
  const upgrade = JSON.parse(cli(["upgrade", "check", "--feed", "-", "--current", "v0.3.0", "--json"], feed)) as {
    up_to_date: boolean;
    next: { version: string; migrations: string[] };
    latest: string;
    breaking: string[];
  };
  expect(upgrade.up_to_date).toBe(false);
  expect(upgrade.next.version).toBe("0.4.0");
  expect(upgrade.next.migrations).toEqual(["20270115000100_notifications", "20270115000200_devices"]);
  expect(upgrade.latest).toBe("0.5.0");
  expect(upgrade.breaking).toEqual(["0.4.0: the fixture setting PARLEY_FIXTURE_OLD is renamed to PARLEY_FIXTURE_NEW"]);

  // Content to compare after the restore: a channel with messages, and one object in the store.
  const { acme } = state();
  const cid = `messaging:backup-${Date.now().toString(36)}`;
  const [type, id] = cid.split(":");
  await server(acme, "POST", "/v1/channels", { type, id, members: [{ user_id: people.ana.id }, { user_id: people.ben.id }] });
  for (const text of ["first before the backup", "second before the backup"]) {
    await server(acme, "POST", `/v1/channels/${type}/${id}/messages`, { user_id: people.ana.id, text });
  }
  compose(["exec", "-T", "parley", "sh", "-c", "mkdir -p /data/e2e && echo backup-probe > /data/e2e/probe.txt"]);

  const name = `backup-${Date.now().toString(36)}`;
  const made = compose(["exec", "-T", "parley", "sh", "/etc/parley/env.sh", "backup", "--out", `/tmp/${name}`]);
  expect(made).toMatch(/backup in \/tmp\/backup-\w+: \d+ tables, \d+ rows, \d+ objects/);
  const host = mkdtempSync(join(tmpdir(), "parley-backup-"));
  try {
    compose(["cp", `parley:/tmp/${name}`, host]);

    restoreStack(["down", "-v", "--remove-orphans"]);
    restoreStack(["run", "--rm", "db-init"]);
    // The documented Compose step: put the key files of the backup into the secrets volume, then restore as parley.
    restoreStack([
      "run",
      "--rm",
      "--no-deps",
      "-v",
      `${join(host, name, "keys")}:/keys:ro`,
      "secrets",
      "cp /keys/master_key /keys/anchor_key /secrets/ && chmod 0444 /secrets/master_key /secrets/anchor_key",
    ]);
    const restored = restoreStack([
      "run",
      "--rm",
      "--no-deps",
      "-v",
      `${join(host, name)}:/backup:ro`,
      "parley",
      "restore",
      "--from",
      "/backup",
      "--verify",
      "--json",
    ]);
    const result = JSON.parse(restored) as { verified: boolean; diff: string[]; tables: number; objects: number };
    expect(result.verified).toBe(true);
    expect(result.diff).toEqual([]);
    expect(result.objects).toBeGreaterThan(0);

    restoreStack(["up", "-d", "--no-build", "--wait"]);
    const b = "http://localhost:18180";
    const history = (await server(acme, "GET", `/v1/channels/${type}/${id}/messages?limit=10`, undefined, b)) as {
      items: { message?: { text: string } }[];
    };
    const texts = history.items.flatMap((i) => (i.message ? [i.message.text] : [])).reverse();
    expect(texts).toEqual(["first before the backup", "second before the backup"]);
    const probe = restoreStack(["exec", "-T", "parley", "cat", "/data/e2e/probe.txt"]);
    expect(probe.trim()).toBe("backup-probe");
    // doctor exits 1 when a check fails; parse its output then too, so the assertion names the check.
    let out: string;
    try {
      out = restoreStack(["exec", "-T", "parley", "sh", "/etc/parley/env.sh", "doctor", "--json"]);
    } catch (err) {
      out = String((err as { stdout?: string }).stdout ?? "");
    }
    const after = JSON.parse(out) as Diagnosis;
    expect(after.checks.filter((c) => !c.pass)).toEqual([]);
  } finally {
    rmSync(host, { recursive: true, force: true });
    if (process.env.PARLEY_E2E_KEEP !== "1") restoreStack(["down", "-v", "--remove-orphans"]);
  }
});

test("SCN-OPS-005 app export with keys and import into an empty instance: equal content, record messages decrypt, chains verify", async () => {
  test.setTimeout(600_000);
  const created = JSON.parse(cli(["app", "create", `move-${Date.now().toString(36)}`])) as { id: string; api_key: string; secret: string };
  const app = { id: created.id, api_key: created.api_key, secret: created.secret };
  await server(app, "POST", "/v1/users", { users: [people.ana, people.ben] });
  await server(app, "POST", "/v1/channel-types", { name: "ledger", record: true });
  const members = [{ user_id: people.ana.id }, { user_id: people.ben.id }];
  await server(app, "POST", "/v1/channels", { type: "messaging", id: "move", members });
  await server(app, "POST", "/v1/channels", { type: "ledger", id: "move", members });
  for (const type of ["messaging", "ledger"]) {
    for (const text of [`${type} one`, `${type} two`]) {
      await server(app, "POST", `/v1/channels/${type}/move/messages`, { user_id: people.ana.id, text });
    }
  }
  const upload = await fetch(`${node1}/v1/channels/messaging/move/uploads?name=notes.txt`, {
    method: "POST",
    headers: { "Parley-Api-Key": app.api_key, Authorization: "Bearer " + userToken(app, people.ana.id), "Content-Type": "text/plain" },
    body: "an upload that moves with the app",
  });
  expect(upload.status).toBe(200);
  const uploadID = ((await upload.json()) as { id: string }).id;
  await server(app, "POST", "/v1/notifications", { user_ids: [people.ben.id], category: "moves", title: "Moved", body: "The app moved." });

  const dir = `/tmp/move-${Date.now().toString(36)}`;
  compose(["exec", "-T", "parley", "sh", "-c", `mkdir -p ${dir} && head -c 32 /dev/urandom | base64 > ${dir}/key`]);
  const made = cli(["app", "export", app.id, "--out", `${dir}/export`, "--with-keys", "--key-file", `${dir}/key`]);
  expect(made).toMatch(/export of move-\w+ in .*: \d+ tables, \d+ rows, 1 objects/);
  const host = mkdtempSync(join(tmpdir(), "parley-move-"));
  try {
    compose(["cp", `parley:${dir}`, host]);
    const local = join(host, dir.slice("/tmp/".length));
    restoreStack(["down", "-v", "--remove-orphans"]);
    restoreStack(["up", "-d", "--no-build", "--wait"]);
    const imported = JSON.parse(
      restoreStack([
        "run",
        "--rm",
        "--no-deps",
        "-v",
        `${local}:/move:ro`,
        "parley",
        "app",
        "import",
        "--from",
        "/move/export",
        "--key-file",
        "/move/key",
      ]),
    ) as { equal: boolean; objects: number; rows: number };
    expect(imported.equal).toBe(true);
    expect(imported.objects).toBe(1);

    // The app's own secret works on the new instance, and every read is the same.
    const b = "http://localhost:18180";
    // The keep-alive pool can hold a socket to the stack of the test before: the first call drops it.
    for (let i = 0; ; i++) {
      const ok = await fetch(b + "/healthz").then(
        (r) => r.ok,
        () => false,
      );
      if (ok) break;
      expect(i).toBeLessThan(20);
      await new Promise((r) => setTimeout(r, 250));
    }
    const strip = (v: unknown) => JSON.stringify(v).replace(/"\$schema":"[^"]*"/g, "");
    for (const path of ["/v1/channels/messaging/move/messages", "/v1/channels/ledger/move/messages", "/v1/channels?limit=50"]) {
      const asAna = (base: string) =>
        fetch(base + path, { headers: { "Parley-Api-Key": app.api_key, Authorization: "Bearer " + userToken(app, people.ana.id) } }).then(
          (r) => r.json(),
        );
      expect(strip(await asAna(b))).toBe(strip(await asAna(node1)));
    }
    const ledger = (await server(app, "GET", "/v1/channels/ledger/move/messages", undefined, b)) as {
      items: { message?: { text: string } }[];
    };
    expect(ledger.items.flatMap((i) => (i.message ? [i.message.text] : [])).sort()).toEqual(["ledger one", "ledger two"]);
    const verify = (await server(app, "GET", "/v1/channels/ledger/move/record/verify", undefined, b)) as { valid: boolean };
    expect(verify.valid).toBe(true);
    const file = await fetch(`${b}/v1/uploads/${uploadID}`, {
      headers: { "Parley-Api-Key": app.api_key, Authorization: "Bearer " + userToken(app, people.ana.id) },
    });
    expect(file.status).toBe(200);
    expect(await file.text()).toBe("an upload that moves with the app");
    const notes = (await (
      await fetch(`${b}/v1/notifications`, {
        headers: { "Parley-Api-Key": app.api_key, Authorization: "Bearer " + userToken(app, people.ben.id) },
      })
    ).json()) as { notifications: { title: string }[] };
    expect(notes.notifications.map((n) => n.title)).toEqual(["Moved"]);
  } finally {
    rmSync(host, { recursive: true, force: true });
    compose(["exec", "-T", "parley", "rm", "-rf", dir]);
    if (process.env.PARLEY_E2E_KEEP !== "1") restoreStack(["down", "-v", "--remove-orphans"]);
  }
});
