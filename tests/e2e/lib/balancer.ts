// A TCP load balancer for the specs. "round-robin" sends each new connection to the next node, with separate turns
// for WebSocket upgrades and other requests, and no stickiness. "failover" uses the first node that accepts the
// connection. It records which node took each connection. A socket counts as one only when the upgrade is the first
// request of its connection: use freshSocket so that a client does not upgrade a pooled HTTP connection.
import { connect, createServer, type Server, type Socket } from "node:net";
import { Agent, WebSocket as UndiciWebSocket } from "undici";

export interface Taken {
  backend: string;
  socket: boolean;
}

export class Balancer {
  #server?: Server;
  #open = new Set<Socket>();
  #turn = { socket: 0, http: 0 };
  port = 0;
  readonly taken: Taken[] = [];

  constructor(
    readonly backends: string[],
    readonly mode: "round-robin" | "failover",
  ) {}

  get url(): string {
    return `http://127.0.0.1:${this.port}`;
  }

  async start(): Promise<void> {
    this.#server = createServer((down) => {
      this.#track(down);
      // Read up to the end of the request line, which says whether this is a WebSocket upgrade.
      let head = Buffer.alloc(0);
      const onData = (chunk: Buffer) => {
        head = Buffer.concat([head, chunk]);
        if (!head.includes("\r\n") && head.length < 1024) return;
        down.off("data", onData);
        down.pause();
        route(head);
      };
      down.on("data", onData);
      const route = (first: Buffer) => {
        const socket = /^GET \/v1\/connect[ ?]/.test(first.toString("latin1", 0, 64));
        const order = this.#order(socket);
        const tryNext = (i: number) => {
          const target = order[i];
          if (!target) return down.destroy();
          const u = new URL(target);
          const up = connect(Number(u.port), u.hostname);
          let connected = false;
          up.once("connect", () => {
            connected = true;
            this.#track(up);
            this.taken.push({ backend: target, socket });
            up.write(first);
            down.pipe(up).pipe(down);
            down.resume();
          });
          up.on("error", () => {
            up.destroy();
            if (!connected) tryNext(i + 1);
          });
        };
        tryNext(0);
      };
    });
    await new Promise<void>((r) => this.#server!.listen(0, "127.0.0.1", () => r()));
    this.port = (this.#server.address() as { port: number }).port;
  }

  #order(socket: boolean): string[] {
    if (this.mode === "failover") return this.backends;
    const key = socket ? "socket" : "http";
    const start = this.#turn[key]++ % this.backends.length;
    return [...this.backends.slice(start), ...this.backends.slice(0, start)];
  }

  #track(s: Socket): void {
    this.#open.add(s);
    s.on("close", () => this.#open.delete(s));
    s.on("error", () => s.destroy());
  }

  async stop(): Promise<void> {
    for (const s of this.#open) s.destroy();
    await new Promise<void>((r) => (this.#server ? this.#server.close(() => r()) : r()));
  }
}

/** A WebSocket class for ParleyClient that opens each socket on a new TCP connection and reports its close code. */
export function freshSocket(onClose?: (code: number) => void): typeof WebSocket {
  class Fresh extends UndiciWebSocket {
    constructor(url: string | URL, protocols?: string | string[]) {
      super(url, { protocols, dispatcher: new Agent() });
      if (onClose) this.addEventListener("close", (e) => onClose(e.code));
    }
  }
  return Fresh as unknown as typeof WebSocket;
}
