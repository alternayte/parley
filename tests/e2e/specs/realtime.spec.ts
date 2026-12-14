import { expect, test } from "@playwright/test";
import type { ParleyClient } from "@parley/client";
import { authed, client, RawSocket } from "../lib/socket";
import { node1, node2, people, server, state, unique } from "../lib/stack";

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
