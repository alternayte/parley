import { expect, test } from "@playwright/test";
import { client } from "../lib/socket";
import { node1, node2, server, state, unique, userToken, type AppState } from "../lib/stack";

async function asUser<T>(app: AppState, userId: string, path: string): Promise<T> {
  const res = await fetch(node1 + path, { headers: { "Parley-Api-Key": app.api_key, Authorization: "Bearer " + userToken(app, userId) } });
  expect(res.status).toBe(200);
  return (await res.json()) as T;
}

async function eventually(check: () => Promise<boolean> | boolean, timeout: number, what: string): Promise<void> {
  const end = Date.now() + timeout;
  while (!(await check())) {
    if (Date.now() > end) throw new Error(`not within ${timeout} ms: ${what}`);
    await new Promise((r) => setTimeout(r, 20));
  }
}

test("SCN-CHAT-009 unread counts per channel and in total, read resets them, silent messages count nothing", async () => {
  const { acme } = state();
  // Own users: other specs run at the same time and change the totals of the shared fixture users.
  const id = unique("unread");
  const cid = `messaging:${id}`;
  const a = { id: `${id}-ana`, name: "Ana" };
  const b = { id: `${id}-ben`, name: "Ben" };
  await server(acme, "POST", "/v1/users", { users: [a, b] });
  await server(acme, "POST", "/v1/channels", { type: "messaging", id, members: [{ user_id: a.id }, { user_id: b.id }] });
  const ana = await client(acme, a.id);
  const ben = await client(acme, b.id);
  const reads: unknown[] = [];
  ana.on("message.read", (e) => reads.push(e));
  const before = (await asUser<{ total_unread_count: number }>(acme, b.id, "/v1/me")).total_unread_count;

  for (let i = 0; i < 5; i++) await ana.sendMessage(cid, { text: `unread ${i}` }).done;
  const t0 = Date.now();
  const serverUnread = async () => {
    const page = await asUser<{ channels: { channel: { cid: string }; unread_count: number }[] }>(acme, b.id, `/v1/channels?cid=${cid}`);
    const me = await asUser<{ total_unread_count: number }>(acme, b.id, "/v1/me");
    return { channel: page.channels[0]?.unread_count, total: me.total_unread_count - before };
  };
  await eventually(
    async () => {
      const s = await serverUnread();
      return s.channel === 5 && s.total === 5;
    },
    1000,
    "the server shows 5 unread for ben",
  );
  await eventually(() => ben.store.channel(cid)?.unreadCount === 5, 1000, "ben's client shows 5 unread");
  expect(Date.now() - t0).toBeLessThan(1000);
  expect(ben.store.snapshot().totalUnread).toBe(before + 5);

  await ben.markRead(cid);
  expect(await serverUnread()).toEqual({ channel: 0, total: 0 });
  expect(ben.store.channel(cid)!.unreadCount).toBe(0);
  await eventually(() => reads.length > 0, 2000, "ana gets message.read");
  expect((reads[0] as { user: { id: string } }).user.id).toBe(b.id);

  await ana.sendMessage(cid, { text: "quiet", silent: true }).done;
  await new Promise((r) => setTimeout(r, 500));
  expect(await serverUnread()).toEqual({ channel: 0, total: 0 });
  expect(ben.store.channel(cid)!.unreadCount).toBe(0);

  // A muted channel does not count in the total.
  await ana.sendMessage(cid, { text: "before the mute" }).done;
  await eventually(async () => (await serverUnread()).total === 1, 1000, "the total shows 1");
  await ben.muteChannel(cid);
  expect((await serverUnread()).total).toBe(0);
  expect(ben.store.snapshot().totalUnread).toBe(before);
  expect(ben.store.channel(cid)!.membership?.muted).toBe(true);
  ana.disconnect();
  ben.disconnect();
});

async function pair(prefix: string): Promise<{ cid: string; a: string; b: string }> {
  const { acme } = state();
  const id = unique(prefix);
  const a = `${id}-ana`;
  const b = `${id}-ben`;
  await server(acme, "POST", "/v1/users", {
    users: [
      { id: a, name: "Ana" },
      { id: b, name: "Ben" },
    ],
  });
  await server(acme, "POST", "/v1/channels", { type: "messaging", id, members: [{ user_id: a }, { user_id: b }] });
  return { cid: `messaging:${id}`, a, b };
}

test("SCN-CHAT-010 typing.start reaches the other member, and typing.stop follows 6 s after the last frame", async () => {
  const { acme } = state();
  const { cid, a, b } = await pair("typing");
  const ana = await client(acme, a, node1);
  const ben = await client(acme, b, node2);
  const frames: { type: string; at: number; user?: { id: string } }[] = [];
  ben.on("typing.start", (e) => frames.push({ type: e.type, at: Date.now(), user: (e as { user?: { id: string } }).user }));
  ben.on("typing.stop", (e) => frames.push({ type: e.type, at: Date.now() }));

  const sent = Date.now();
  ana.startTyping(cid);
  await eventually(() => frames.length === 1, 3000, "ben gets typing.start");
  expect(frames[0]).toMatchObject({ type: "typing.start", user: { id: a } });
  expect(ben.store.channel(cid)!.typing.has(a)).toBe(true);
  await eventually(() => frames.length === 2, 8000, "ben gets typing.stop");
  expect(frames[1].type).toBe("typing.stop");
  const after = frames[1].at - sent;
  expect(after).toBeGreaterThan(5500);
  expect(after).toBeLessThan(7500);
  expect(ben.store.channel(cid)!.typing.size).toBe(0);
  ana.disconnect();
  ben.disconnect();
});

test("SCN-CHAT-011 presence reaches a member in a shared channel; an invisible user shows offline and sends nothing", async () => {
  const { acme } = state();
  const { cid, a, b } = await pair("presence");
  const ana = await client(acme, a, node1);
  const seen: { id: string; online: boolean }[] = [];
  ana.on("user.presence.changed", (e) => {
    const f = e as unknown as { user: { id: string }; online: boolean };
    if (f.user.id === b) seen.push({ id: f.user.id, online: f.online });
  });
  const online = () => ana.store.channel(cid)!.members.find((m) => m.user.id === b)?.user.online;

  let ben = await client(acme, b, node2);
  await eventually(() => seen.length === 1, 3000, "ana gets ben online");
  expect(seen[0].online).toBe(true);
  expect(online()).toBe(true);
  ben.disconnect();
  await eventually(() => seen.length === 2, 3000, "ana gets ben offline");
  expect(seen[1].online).toBe(false);

  await server(acme, "PATCH", `/v1/users/${b}`, { invisible: true });
  ben = await client(acme, b, node2);
  await new Promise((r) => setTimeout(r, 1500));
  expect(seen.length).toBe(2);
  await ana.getChannel(cid);
  expect(online()).toBe(false);
  ana.disconnect();
  ben.disconnect();
});
