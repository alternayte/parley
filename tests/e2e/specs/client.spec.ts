import { expect, test } from "@playwright/test";
import { ParleyClient } from "@parley/client";
import { createServer, connect, type Server, type Socket } from "node:net";
import { node1, people, server, state, unique, userToken } from "../lib/stack";

/** A TCP proxy in front of node 1 whose network can be cut and restored. */
class Flaky {
  #server?: Server;
  #sockets = new Set<Socket>();
  port = 0;
  readonly target = new URL(node1);

  async start(): Promise<void> {
    this.#server = createServer((down) => {
      const up = connect(Number(this.target.port), this.target.hostname);
      for (const s of [down, up]) {
        this.#sockets.add(s);
        s.on("close", () => this.#sockets.delete(s));
        s.on("error", () => s.destroy());
      }
      down.pipe(up).pipe(down);
    });
    await new Promise<void>((r) => this.#server!.listen(this.port, "127.0.0.1", () => r()));
    this.port = (this.#server.address() as { port: number }).port;
  }

  /** Drops every open connection and refuses new ones. */
  async cut(): Promise<void> {
    await new Promise<void>((r) => {
      this.#server!.close(() => r());
      for (const s of this.#sockets) s.destroy();
    });
  }
}

test("SCN-UX-001 a 20 s network drop during 10 sends loses nothing and makes no duplicate", async () => {
  test.setTimeout(150_000);
  const { acme } = state();
  const id = unique("drop");
  const cid = `messaging:${id}`;
  await server(acme, "POST", "/v1/channels", { type: "messaging", id, members: [{ user_id: people.ana.id }, { user_id: people.ben.id }] });

  const net = new Flaky();
  await net.start();
  const ana = new ParleyClient({
    baseUrl: `http://127.0.0.1:${net.port}`,
    apiKey: acme.api_key,
    tokenProvider: async () => userToken(acme, people.ana.id),
  });
  await ana.connect();
  expect(ana.state).toBe("open");

  const sends: Promise<unknown>[] = [];
  for (let i = 0; i < 3; i++) sends.push(ana.sendMessage(cid, { text: `drop ${i}` }).done);
  await Promise.all(sends);
  sends.push(ana.sendMessage(cid, { text: "drop 3" }).done); // in flight when the network drops
  await net.cut();
  for (let i = 4; i < 10; i++) {
    sends.push(ana.sendMessage(cid, { text: `drop ${i}` }).done);
    await new Promise((r) => setTimeout(r, 500));
  }
  await new Promise((r) => setTimeout(r, 20_000 - 3000));
  expect(ana.state).toBe("reconnecting");
  await net.start();

  await Promise.all(sends);
  const end = Date.now() + 60_000;
  while (ana.state !== "open" && Date.now() < end) await new Promise((r) => setTimeout(r, 100));
  expect(ana.state).toBe("open");

  const { items } = await server<{ items: { type: string; seq: number; message?: { id: string; text: string } }[] }>(
    acme,
    "GET",
    `/v1/channels/messaging/${id}/messages?limit=100`,
  );
  const stored = items.filter((x) => x.type === "message").reverse();
  expect(stored.map((x) => x.message!.text)).toEqual([...Array(10).keys()].map((i) => `drop ${i}`));
  expect(stored.map((x) => x.seq)).toEqual([...Array(10).keys()].map((i) => i + 1));

  const local = ana.store.channel(cid)!.messages;
  expect(local.map((m) => [m.id, m.seq, m.text, m.status])).toEqual(stored.map((x) => [x.message!.id, x.seq, x.message!.text, "sent"]));
  ana.disconnect();
  await net.cut();
});
