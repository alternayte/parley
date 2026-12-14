import { expect, test } from "@playwright/test";
import { client } from "../lib/socket";
import { node1, server, state, unique, userToken, type AppState } from "../lib/stack";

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
  ana.disconnect();
  ben.disconnect();
});
