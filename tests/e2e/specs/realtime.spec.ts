import { expect, test } from "@playwright/test";
import { ParleyClient } from "@parley/client";
import { authed, client, RawSocket } from "../lib/socket";
import { node1, node2, cutDatabase, people, psql, server, state, unique, userToken } from "../lib/stack";

type Ev = { type: string; [k: string]: unknown };

function record(c: ParleyClient): Ev[] {
  const got: Ev[] = [];
  c.on("*", (e) => got.push(e as Ev));
  return got;
}

async function until(check: () => boolean, timeout: number, what: string): Promise<void> {
  const end = Date.now() + timeout;
  while (!check()) {
    if (Date.now() > end) throw new Error(`timed out: ${what}`);
    await new Promise((r) => setTimeout(r, 10));
  }
}

test("SCN-RT-001 socket handshake, auth timeout, bad token and idle close", async () => {
  const { acme } = state();
  const silent = new RawSocket(node1);
  await silent.opened();
  const t0 = Date.now();
  expect(await silent.closed).toBe(4000);
  expect(Date.now() - t0).toBeGreaterThanOrEqual(4500);

  const bad = new RawSocket(node1);
  await bad.send({ type: "auth", api_key: acme.api_key, token: "not.a.token" });
  expect(await bad.closed).toBe(4001);

  const good = await authed(acme, people.ana.id);
  const ok = good.frames.find((f) => f.type === "connection.ok")!;
  expect(ok.heartbeat_s).toBe(25);
  const t1 = Date.now();
  expect(await good.closed).toBe(4000);
  const idle = Date.now() - t1;
  expect(idle).toBeGreaterThanOrEqual(59_000);
  expect(idle).toBeLessThan(65_000);
});

test("SCN-RT-002 members get message events in order; other apps get nothing; user.updated reaches members", async () => {
  const { acme, other } = state();
  const id = unique("rt2");
  await server(acme, "POST", "/v1/channels", { type: "messaging", id, members: [{ user_id: people.ana.id }, { user_id: people.ben.id }] });
  const cid = `messaging:${id}`;
  const ana = await client(acme, people.ana.id);
  const ben = await client(acme, people.ben.id);
  const mallory = await authed(other, people.mallory.id);
  const got = record(ben);

  const m = await ana.sendMessage(cid, { text: "first" }).done;
  await ana.editMessage(m.id, { text: "first, edited" });
  await ana.deleteMessage(m.id);
  await server(acme, "PATCH", `/v1/users/${people.ana.id}`, { name: people.ana.name + " (away)" });

  await until(() => got.some((e) => e.type === "user.updated"), 5000, "user.updated");
  const mine = got.filter((e) => (e as { cid?: string }).cid === cid).map((e) => e.type);
  expect(mine).toEqual(["message.new", "message.updated", "message.deleted"]);
  const upd = got.find((e) => e.type === "user.updated") as unknown as { user: { id: string; name: string } };
  expect(upd.user.id).toBe(people.ana.id);
  expect(mallory.frames.filter((f) => f.type !== "connection.ok" && f.type !== "health.check")).toEqual([]);

  await server(acme, "PATCH", `/v1/users/${people.ana.id}`, { name: people.ana.name });
  ana.disconnect();
  ben.disconnect();
  mallory.close();
});

test("SCN-RT-003 a message sent on node 1 reaches a member on node 2", async () => {
  const { acme } = state();
  const id = unique("rt3");
  await server(acme, "POST", "/v1/channels", { type: "messaging", id, members: [{ user_id: people.ana.id }, { user_id: people.ben.id }] });
  const cid = `messaging:${id}`;
  const ana = await client(acme, people.ana.id, node1);
  const ben = await client(acme, people.ben.id, node2);
  const got = record(ben);
  for (let i = 0; i < 5; i++) {
    const sent = Date.now();
    const m = await ana.sendMessage(cid, { text: `across ${i}` }).done;
    await until(() => got.some((e) => (e as { message?: { id: string } }).message?.id === m.id), 2000, `message ${i} on node 2`);
    expect(Date.now() - sent).toBeLessThan(1000);
  }
  expect(ben.store.channel(cid)!.messages.map((m) => m.text)).toEqual([0, 1, 2, 3, 4].map((i) => `across ${i}`));
  ana.disconnect();
  ben.disconnect();
});

test("SCN-RT-005 a token that expires gets token.expiring and a refresh without a reconnect; revoked tokens close with 4001 within 60 s", async () => {
  test.setTimeout(240_000);
  const { acme } = state();
  const id = unique("refresh");
  await server(acme, "POST", "/v1/users", { users: [{ id, name: "Refresh" }] });
  let calls = 0;
  const c = new ParleyClient({
    baseUrl: node1,
    apiKey: acme.api_key,
    tokenProvider: async () => userToken(acme, id, ++calls === 1 ? 90 : 3600),
  });
  const got = record(c);
  const states: string[] = [];
  c.onState((s) => states.push(s));
  await c.connect();
  await until(() => got.some((e) => e.type === "token.expiring"), 45_000, "token.expiring within 45 s");
  await until(() => calls >= 2, 2000, "the client asks for a new token");
  // The old token expires at 90 s; the socket must stay open on the refreshed token.
  await new Promise((r) => setTimeout(r, 65_000));
  expect(states).toEqual(["connecting", "open"]);
  expect(got.filter((e) => e.type === "connection.ok")).toHaveLength(1);
  c.disconnect();

  const s = await authed(acme, id);
  await new Promise((r) => setTimeout(r, 1100)); // the token's iat is now before the revocation second
  await server(acme, "POST", `/v1/users/${id}/revoke-tokens`);
  const t0 = Date.now();
  expect(await s.closed).toBe(4001);
  expect(Date.now() - t0).toBeLessThan(60_000);
});

test("SCN-RT-006 an 11th socket closes with 4009 and a 65 KB frame with 4000", async () => {
  const { acme } = state();
  const id = unique("limits");
  await server(acme, "POST", "/v1/users", { users: [{ id, name: "Limits" }] });
  const ten: RawSocket[] = [];
  for (let i = 0; i < 10; i++) ten.push(await authed(acme, id));
  const eleventh = new RawSocket(node1);
  await eleventh.send({ type: "auth", api_key: acme.api_key, token: userToken(acme, id) });
  expect(await eleventh.closed).toBe(4009);
  for (const s of ten) s.close();

  const big = await authed(acme, id);
  big.ws.send(JSON.stringify({ type: "ping", pad: "x".repeat(65 * 1024) }));
  expect(await big.closed).toBe(4000);

  // The slow-consumer close (4010) runs in the Go harness: the Compose port proxy reads the socket for the client.
});

test("SCN-RT-004 a node that loses the database for 8 s sends resync.required after it recovers; a long open transaction delays only its own event", async () => {
  const { acme } = state();
  const id = unique("outage");
  const a = `${id}-ana`;
  const b = `${id}-ben`;
  const cid = `messaging:${id}`;
  await server(acme, "POST", "/v1/users", {
    users: [
      { id: a, name: "Ana" },
      { id: b, name: "Ben" },
    ],
  });
  await server(acme, "POST", "/v1/channels", { type: "messaging", id, members: [{ user_id: a }, { user_id: b }] });
  const ana = await client(acme, a, node1);
  const ben = await client(acme, b, node2);
  const got = record(ben);

  // Node 2 cannot reach the database for 8 s; node 1 keeps working.
  const outage = cutDatabase("parley-2", 8000);
  await new Promise((r) => setTimeout(r, 500));
  const sent: string[] = [];
  for (let i = 0; i < 3; i++) sent.push((await ana.sendMessage(cid, { text: `during ${i}` }).done).id);
  await outage;
  await until(() => got.some((e) => e.type === "resync.required"), 10_000, "ben gets resync.required after the outage");
  await until(
    () => sent.every((m) => ben.store.channel(cid)?.messages.some((x) => x.id === m)),
    5000,
    "ben's client shows every message after the resync",
  );

  // A transaction that appends an event and stays open for 10 s.
  const row = await psql(`SELECT members_version FROM parley.channels WHERE app_id = '${acme.id}' AND cid = '${cid}'`);
  const held = psql(`BEGIN;
    INSERT INTO parley.event_log (app_id, cid, kind, refs, members_version, dispatch_partition)
    VALUES ('${acme.id}', '${cid}', 'channel.updated', '{}', ${Number(row)},
            (abs(hashtextextended('${cid}', 0)) % (SELECT partitions FROM parley.dispatch_config))::int);
    SELECT pg_sleep(10);
    COMMIT;`);
  const heldStart = Date.now();
  await new Promise((r) => setTimeout(r, 1000));
  const before = got.length;
  let arrived = 0;
  const off = ben.on("message.new", () => (arrived = arrived || Date.now()));
  const m = await ana.sendMessage(cid, { text: "while a transaction is open" }).done;
  const answered = Date.now();
  await until(
    () => got.slice(before).some((e) => e.type === "message.new" && (e.message as { id: string }).id === m.id),
    2000,
    "the new message",
  );
  off();
  // The event reaches the socket at most 100 ms after the send commits (the send answers after its commit).
  expect(arrived - answered).toBeLessThan(100);
  expect(got.slice(before).some((e) => e.type === "channel.updated")).toBe(false);
  await held;
  await until(() => got.some((e) => e.type === "channel.updated" && e.cid === cid), 2000, "the held event after its commit");
  expect(Date.now() - heldStart).toBeGreaterThanOrEqual(10_000);
  ana.disconnect();
  ben.disconnect();
});
