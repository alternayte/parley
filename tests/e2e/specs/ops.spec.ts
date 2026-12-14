import { expect, test } from "@playwright/test";
import { ParleyClient } from "@parley/client";
import { request } from "node:http";
import { Balancer, freshSocket } from "../lib/balancer";
import { ExtraNode, node1, node2, psql, server, state, unique, userToken } from "../lib/stack";

// These specs start and stop a third node, so they run one after the other.
test.describe.configure({ mode: "serial" });

const extra = new ExtraNode();

test.beforeAll(async () => {
  test.setTimeout(120_000);
  await extra.start();
});

test.afterAll(() => extra.remove());

/** Sends one request on its own TCP connection, so a balancer picks a node for it. */
function call(
  base: string,
  method: string,
  path: string,
  headers: Record<string, string>,
  body?: unknown,
): Promise<{ status: number; body: string }> {
  return new Promise((resolve, reject) => {
    const u = new URL(base + path);
    const data = body === undefined ? undefined : JSON.stringify(body);
    const req = request(
      {
        host: u.hostname,
        port: u.port,
        path: u.pathname + u.search,
        method,
        agent: false,
        headers: { ...headers, ...(data ? { "Content-Type": "application/json" } : {}) },
      },
      (res) => {
        let text = "";
        res.on("data", (d) => (text += d));
        res.on("end", () => resolve({ status: res.statusCode ?? 0, body: text }));
      },
    );
    req.on("error", reject);
    req.end(data);
  });
}

async function until(cond: () => boolean | Promise<boolean>, ms: number, what: string): Promise<void> {
  const end = Date.now() + ms;
  while (!(await cond())) {
    if (Date.now() > end) throw new Error(`timed out: ${what}`);
    await new Promise((r) => setTimeout(r, 100));
  }
}

test("SCN-OPS-003 two nodes behind a round-robin balancer need no stickiness, and each job runs once per period", async () => {
  test.setTimeout(240_000);
  const { acme } = state();
  const id = unique("ops3");
  const users = [0, 1, 2, 3].map((i) => `${id}-u${i}`);
  await server(acme, "POST", "/v1/users", { users: users.map((u) => ({ id: u, name: u })) });
  await server(acme, "POST", "/v1/channels", { type: "messaging", id, members: users.map((user_id) => ({ user_id })) });

  const lb = new Balancer([node1, node2], "round-robin");
  await lb.start();
  const clients = users.map(
    (u) =>
      new ParleyClient({ baseUrl: lb.url, apiKey: acme.api_key, tokenProvider: async () => userToken(acme, u), WebSocket: freshSocket() }),
  );
  try {
    for (const c of clients) await c.connect();
    const socketNodes = new Set(lb.taken.filter((t) => t.socket).map((t) => t.backend));
    expect([...socketNodes].sort()).toEqual([node1, node2].sort());

    // Each send is a new connection, so the sends alternate between the nodes; every socket gets every message in order.
    const headers = { "Parley-Api-Key": acme.api_key, Authorization: "Bearer " + userToken(acme, users[0]!) };
    for (let i = 0; i < 6; i++) {
      const res = await call(lb.url, "POST", `/v1/channels/messaging/${id}/messages`, headers, { text: `rr ${i}` });
      expect(res.status, res.body).toBe(200);
    }
    const httpNodes = new Set(lb.taken.filter((t) => !t.socket).map((t) => t.backend));
    expect(httpNodes.size).toBe(2);
    for (const c of clients) {
      await until(
        () => (c.store.channel(`messaging:${id}`)?.messages ?? []).filter((m) => (m.text ?? "").startsWith("rr ")).length === 6,
        10_000,
        "every socket gets the six messages",
      );
      const texts = c.store
        .channel(`messaging:${id}`)!
        .messages.filter((m) => (m.text ?? "").startsWith("rr "))
        .map((m) => m.text);
      expect(texts).toEqual([0, 1, 2, 3, 4, 5].map((i) => `rr ${i}`));
    }
  } finally {
    for (const c of clients) c.disconnect();
    await lb.stop();
  }

  // Node 1 and the extra node both run jobs. Make one job due: within a tick one node runs it, and the other does not.
  const runs = async () => Number(await psql("SELECT runs FROM parley.job_runs WHERE name = 'auth_cleanup'"));
  const before = Number(
    await psql("UPDATE parley.job_runs SET last_run_at = now() - interval '2 hours' WHERE name = 'auth_cleanup' RETURNING runs"),
  );
  await until(async () => (await runs()) > before, 75_000, "a node runs the due job");
  await new Promise((r) => setTimeout(r, 65_000)); // both nodes tick again
  expect(await runs()).toBe(before + 1);
});

test("SCN-CORE-006 SIGTERM closes 100 sockets with 1012, the node exits within 30 s, and the clients reconnect to another node", async () => {
  test.setTimeout(180_000);
  const { acme } = state();
  const id = unique("core6");
  const users = Array.from({ length: 100 }, (_, i) => `${id}-u${i}`);
  await server(acme, "POST", "/v1/users", { users: users.map((u) => ({ id: u, name: u })) });
  await server(acme, "POST", "/v1/channels", { type: "messaging", id, members: users.map((user_id) => ({ user_id })) });

  // Record the close codes of every socket each client opens.
  const closes = new Map<ParleyClient, number[]>();
  const lb = new Balancer([extra.url, node1], "failover");
  await lb.start();
  const clients: ParleyClient[] = [];
  try {
    for (const u of users) {
      const codes: number[] = [];
      const c = new ParleyClient({
        baseUrl: lb.url,
        apiKey: acme.api_key,
        tokenProvider: async () => userToken(acme, u),
        WebSocket: freshSocket((code) => codes.push(code)),
      });
      closes.set(c, codes);
      clients.push(c);
      await c.connect();
    }
    expect(lb.taken.filter((t) => t.socket).every((t) => t.backend === extra.url)).toBe(true);
    const before = lb.taken.length;

    const { ms, exitCode } = await extra.stop();
    expect(exitCode, extra.logs()).toBe(0);
    expect(ms).toBeLessThan(30_000);
    await until(() => clients.every((c) => closes.get(c)!.length > 0), 5_000, "every socket closes");
    expect(clients.map((c) => closes.get(c)![0])).toEqual(users.map(() => 1012));

    await until(() => clients.every((c) => c.state === "open"), 60_000, "every client reconnects");
    const after = lb.taken.slice(before).filter((t) => t.socket);
    expect(after.length).toBeGreaterThanOrEqual(100);
    expect(after.every((t) => t.backend === node1)).toBe(true);

    await server(acme, "POST", `/v1/channels/messaging/${id}/messages`, { user_id: users[0], text: "after the restart" });
    await until(
      () => clients.every((c) => c.store.channel(`messaging:${id}`)?.messages.some((m) => m.text === "after the restart")),
      15_000,
      "every client gets the message after the reconnect",
    );
  } finally {
    for (const c of clients) c.disconnect();
    await lb.stop();
  }
});
