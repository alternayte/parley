// A raw protocol v1 socket for checks below the client SDK: close codes, origins and frame order.
import { ParleyClient } from "@parley/client";
import { node1, userToken, type AppState } from "./stack";

export type Frame = { type: string; [k: string]: unknown };

export class RawSocket {
  readonly ws: WebSocket;
  readonly frames: Frame[] = [];
  readonly closed: Promise<number>;
  #waiters: (() => void)[] = [];

  constructor(base: string, origin?: string) {
    const url = base.replace(/^http/, "ws") + "/v1/connect";
    this.ws = new (WebSocket as unknown as new (u: string, o: unknown) => WebSocket)(url, {
      protocols: ["parley.v1"],
      headers: origin ? { Origin: origin } : {},
    });
    this.closed = new Promise((resolve) => this.ws.addEventListener("close", (e) => resolve(e.code)));
    this.ws.addEventListener("message", (e) => {
      this.frames.push(JSON.parse(String(e.data)) as Frame);
      for (const w of this.#waiters.splice(0)) w();
    });
  }

  opened(): Promise<void> {
    return new Promise((resolve, reject) => {
      if (this.ws.readyState === WebSocket.OPEN) return resolve();
      this.ws.addEventListener("open", () => resolve());
      this.ws.addEventListener("error", () => reject(new Error("socket error")));
    });
  }

  async send(v: unknown): Promise<void> {
    await this.opened();
    this.ws.send(JSON.stringify(v));
  }

  /** Waits for the first frame that matches, from the start of the socket. */
  async waitFor(match: (f: Frame) => boolean, timeout = 5000): Promise<Frame> {
    const until = Date.now() + timeout;
    for (;;) {
      const f = this.frames.find(match);
      if (f) return f;
      const left = until - Date.now();
      if (left <= 0) throw new Error(`no matching frame within ${timeout} ms; got ${JSON.stringify(this.frames.map((x) => x.type))}`);
      await new Promise<void>((resolve) => {
        const t = setTimeout(resolve, left);
        this.#waiters.push(() => {
          clearTimeout(t);
          resolve();
        });
      });
    }
  }

  close(): void {
    this.ws.close(1000);
  }
}

/** Opens a socket and authenticates it as the user. Resolves after connection.ok. */
export async function authed(app: AppState, userId: string, base = node1, origin?: string): Promise<RawSocket> {
  const s = new RawSocket(base, origin);
  await s.send({ type: "auth", api_key: app.api_key, token: userToken(app, userId), client: { sdk: "e2e", version: "1" } });
  await s.waitFor((f) => f.type === "connection.ok");
  return s;
}

/** A connected @parley/client for the user. */
export async function client(app: AppState, userId: string, base = node1): Promise<ParleyClient> {
  const c = new ParleyClient({ baseUrl: base, apiKey: app.api_key, tokenProvider: async () => userToken(app, userId) });
  await c.connect();
  return c;
}
