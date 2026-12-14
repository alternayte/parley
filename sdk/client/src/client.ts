import type {
  ChannelItem,
  ChannelPage,
  ConnectionOk,
  Event,
  HistoryItem,
  Message,
  Participant,
  Problem,
  SeqSkip,
} from "./gen/types.gen.ts";
import { Store, type StoredMessage } from "./store.ts";

export interface ParleyOptions {
  /** The Parley server, for example https://chat.example.com. */
  baseUrl: string;
  /** The app API key. */
  apiKey: string;
  /** Returns a valid user token. The client calls it at start, before a token expires and after a 401. */
  tokenProvider: () => Promise<string>;
  /** WebSocket class; defaults to the global one (browsers, Node 22, React Native). */
  WebSocket?: typeof WebSocket;
  /** fetch function; defaults to the global one. */
  fetch?: typeof fetch;
  /** Called with errors that the client handles itself, such as a lost connection. */
  onError?: (err: unknown) => void;
}

export type ConnectionState = "idle" | "connecting" | "open" | "reconnecting" | "closed";

/** A failed API call, with the RFC 9457 problem body. */
export class ParleyError extends Error {
  readonly status: number;
  readonly problem?: Problem;
  constructor(status: number, problem?: Problem, message?: string) {
    super(message ?? problem?.detail ?? problem?.title ?? `request failed with status ${status}`);
    this.name = "ParleyError";
    this.status = status;
    this.problem = problem;
  }
  get code(): string | undefined {
    return this.problem?.code;
  }
}

/** A network failure: the request may or may not have reached the server. */
class NetworkError extends Error {}

export interface SendInput {
  text?: string;
  custom?: Record<string, unknown>;
  mentions?: string[];
  parent_id?: string;
  show_in_channel?: boolean;
  quoted_message_id?: string;
  silent?: boolean;
}

export interface ListChannelsInput {
  type?: string[];
  cid?: string[];
  has_unread?: boolean;
  member?: string;
  custom?: Record<string, unknown>;
  sort?: "last_visible_at" | "created_at" | "unread_count";
  limit?: number;
  cursor?: string;
}

type EventHandler = (e: Event | SeqSkip | { type: string; [k: string]: unknown }) => void;

const MIN_BACKOFF = 1000;
const MAX_BACKOFF = 30000;

/**
 * The Parley client: REST calls, one realtime socket with reconnects, and a normalized store.
 */
export class ParleyClient {
  readonly store = new Store();
  #o: Required<Pick<ParleyOptions, "baseUrl" | "apiKey" | "tokenProvider">> & ParleyOptions;
  #token?: string;
  #ws?: WebSocket;
  #state: ConnectionState = "idle";
  #attempt = 0;
  #timer?: ReturnType<typeof setTimeout>;
  #heartbeat?: ReturnType<typeof setInterval>;
  #handlers = new Map<string, Set<EventHandler>>();
  #stateHandlers = new Set<(s: ConnectionState) => void>();
  #queues = new Map<string, Promise<unknown>>();
  #catchingUp = new Set<string>();
  #stopped = false;
  #wasOpen = false;

  constructor(o: ParleyOptions) {
    this.#o = { ...o, baseUrl: o.baseUrl.replace(/\/+$/, "") };
  }

  get state(): ConnectionState {
    return this.#state;
  }

  /** Listens to one event type, or "*" for all. Returns the unsubscribe function. */
  on(type: string, fn: EventHandler): () => void {
    let set = this.#handlers.get(type);
    if (!set) this.#handlers.set(type, (set = new Set()));
    set.add(fn);
    return () => set!.delete(fn);
  }

  onState(fn: (s: ConnectionState) => void): () => void {
    this.#stateHandlers.add(fn);
    return () => this.#stateHandlers.delete(fn);
  }

  /** Loads the user and the channel list, then opens the socket. Resolves on connection.ok. */
  async connect(): Promise<void> {
    this.#stopped = false;
    const me = await this.request<{ user: Participant; total_unread_count: number }>("GET", "/v1/me");
    this.store.setMe(me.user, me.total_unread_count);
    await this.queryChannels({ limit: 30 }, true);
    await new Promise<void>((resolve, reject) => this.#open(resolve, reject));
  }

  /** Closes the socket and stops reconnects. */
  disconnect(): void {
    this.#stopped = true;
    clearTimeout(this.#timer);
    clearInterval(this.#heartbeat);
    this.#ws?.close(1000, "client disconnect");
    this.#ws = undefined;
    this.#setState("closed");
  }

  // ---- REST ----

  async queryChannels(q: ListChannelsInput = {}, replaceOrder = false): Promise<ChannelPage> {
    const p = new URLSearchParams();
    for (const t of q.type ?? []) p.append("type", t);
    for (const c of q.cid ?? []) p.append("cid", c);
    if (q.has_unread !== undefined) p.set("has_unread", String(q.has_unread));
    if (q.member) p.set("member", q.member);
    if (q.custom) p.set("custom", JSON.stringify(q.custom));
    if (q.sort) p.set("sort", q.sort);
    if (q.limit) p.set("limit", String(q.limit));
    if (q.cursor) p.set("cursor", q.cursor);
    const qs = p.toString();
    const page = await this.request<ChannelPage>("GET", "/v1/channels" + (qs ? "?" + qs : ""));
    this.store.upsertItems(page.channels ?? [], replaceOrder);
    return page;
  }

  /** Creates a channel by type and ID, or gets the distinct channel of a member set when id is left out. */
  async createChannel(input: {
    type: string;
    id?: string;
    name?: string;
    members: string[];
    custom?: Record<string, unknown>;
  }): Promise<ChannelItem> {
    const item = await this.request<ChannelItem>("POST", "/v1/channels", {
      type: input.type,
      id: input.id,
      name: input.name,
      custom: input.custom,
      members: input.members.map((user_id) => ({ user_id })),
    });
    this.store.upsertItems([item]);
    return item;
  }

  async getChannel(cid: string): Promise<ChannelItem> {
    const item = await this.request<ChannelItem>("GET", `/v1/channels/${path(cid)}`);
    this.store.upsertItems([item]);
    return item;
  }

  /** Loads history. Without options it loads the newest page. */
  async loadHistory(cid: string, page: { before?: number; after?: number; around?: number; limit?: number } = {}): Promise<HistoryItem[]> {
    const p = new URLSearchParams();
    for (const [k, v] of Object.entries(page)) if (v !== undefined) p.set(k, String(v));
    const qs = p.toString();
    const res = await this.request<{ items: HistoryItem[] }>("GET", `/v1/channels/${path(cid)}/messages` + (qs ? "?" + qs : ""));
    this.store.applyHistory(cid, res.items);
    return res.items;
  }

  /**
   * Sends a message optimistically. The store shows it at once as pending. Network errors retry with the same
   * client_msg_id, so the server keeps one copy. Sends in one channel go out in order.
   */
  sendMessage(cid: string, input: SendInput): { clientMsgId: string; done: Promise<Message> } {
    const clientMsgId = randomID();
    const me = this.store.snapshot().me;
    const now = new Date().toISOString();
    const pending: StoredMessage = {
      id: "pending:" + clientMsgId,
      cid,
      seq: 0,
      type: "regular",
      text: input.text ?? "",
      user: me,
      mentioned_users: [],
      attachments: [],
      custom: input.custom ?? {},
      parent_id: input.parent_id,
      client_msg_id: clientMsgId,
      revision: 1,
      reply_count: 0,
      thread_participants: [],
      created_at: now,
      updated_at: now,
      status: "pending",
    } as StoredMessage;
    this.store.addPending(cid, pending);
    const prev = this.#queues.get(cid) ?? Promise.resolve();
    const done = prev.catch(() => undefined).then(() => this.#sendWithRetry(cid, { ...input, client_msg_id: clientMsgId }));
    this.#queues.set(cid, done);
    done.catch(() => this.store.markFailed(cid, clientMsgId));
    return { clientMsgId, done };
  }

  async #sendWithRetry(cid: string, body: SendInput & { client_msg_id: string }): Promise<Message> {
    let wait = MIN_BACKOFF;
    for (;;) {
      try {
        const m = await this.request<Message>("POST", `/v1/channels/${path(cid)}/messages`, body);
        this.store.applyMessage(cid, m, true);
        return m;
      } catch (err) {
        const retry = err instanceof NetworkError || (err instanceof ParleyError && (err.status >= 500 || err.status === 429));
        if (!retry || this.#stopped) throw err;
        await sleep(jitter(wait));
        wait = Math.min(wait * 2, MAX_BACKOFF);
      }
    }
  }

  async editMessage(id: string, input: { text?: string; custom?: Record<string, unknown> }): Promise<Message> {
    const m = await this.request<Message>("PATCH", `/v1/messages/${encodeURIComponent(id)}`, input);
    this.store.applyMessage(m.cid, m, false);
    return m;
  }

  async deleteMessage(id: string): Promise<Message> {
    const m = await this.request<Message>("DELETE", `/v1/messages/${encodeURIComponent(id)}`);
    this.store.applyMessage(m.cid, m, false);
    return m;
  }

  /** Marks a channel read up to seq, or to the latest message. */
  async markRead(cid: string, seq?: number): Promise<void> {
    const res = await this.request<{ last_read_seq: number; total_unread_count: number }>(
      "POST",
      `/v1/channels/${path(cid)}/read`,
      seq ? { seq } : {},
    );
    this.store.setRead(cid, res.last_read_seq, res.total_unread_count);
  }

  /** Sends one API request with the API key and the current token. A 401 gets one new token and one retry. */
  async request<T>(method: string, p: string, body?: unknown): Promise<T> {
    for (let attempt = 0; ; attempt++) {
      const token = await this.#currentToken(attempt > 0);
      let res: Response;
      try {
        res = await (this.#o.fetch ?? fetch)(this.#o.baseUrl + p, {
          method,
          headers: {
            "Parley-Api-Key": this.#o.apiKey,
            Authorization: "Bearer " + token,
            ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
          },
          body: body !== undefined ? JSON.stringify(body) : undefined,
        });
      } catch (err) {
        throw new NetworkError(err instanceof Error ? err.message : String(err));
      }
      if (res.status === 401 && attempt === 0) continue;
      if (res.status === 204) return undefined as T;
      const text = await res.text();
      const data = text ? JSON.parse(text) : undefined;
      if (!res.ok) throw new ParleyError(res.status, data as Problem);
      return data as T;
    }
  }

  async #currentToken(fresh: boolean): Promise<string> {
    if (!this.#token || fresh) this.#token = await this.#o.tokenProvider();
    return this.#token;
  }

  // ---- Socket ----

  #setState(s: ConnectionState): void {
    if (this.#state === s) return;
    this.#state = s;
    for (const fn of this.#stateHandlers) fn(s);
  }

  #open(resolve?: () => void, reject?: (e: unknown) => void): void {
    if (this.#stopped) return;
    this.#setState(this.#wasOpen ? "reconnecting" : "connecting");
    const WS = this.#o.WebSocket ?? globalThis.WebSocket;
    if (!WS) {
      reject?.(new Error("no WebSocket implementation: pass options.WebSocket"));
      return;
    }
    const url = this.#o.baseUrl.replace(/^http/, "ws") + "/v1/connect";
    let ws: WebSocket;
    try {
      ws = new WS(url, "parley.v1");
    } catch (err) {
      reject?.(err);
      this.#scheduleReconnect();
      return;
    }
    this.#ws = ws;
    let authed = false;
    ws.onopen = async () => {
      try {
        const token = await this.#currentToken(false);
        ws.send(JSON.stringify({ type: "auth", api_key: this.#o.apiKey, token, client: { sdk: "@parley/client", version: "0.0.1" } }));
      } catch (err) {
        this.#o.onError?.(err);
        ws.close();
      }
    };
    ws.onmessage = (ev) => {
      let frame: { type: string; [k: string]: unknown };
      try {
        frame = JSON.parse(String(ev.data));
      } catch {
        return;
      }
      if (frame.type === "connection.ok") {
        authed = true;
        const ok = frame as unknown as ConnectionOk;
        this.#attempt = 0;
        const reconnected = this.#wasOpen;
        this.#wasOpen = true;
        this.#setState("open");
        clearInterval(this.#heartbeat);
        this.#heartbeat = setInterval(() => this.#send({ type: "ping" }), Math.max(5, ok.heartbeat_s) * 1000);
        if (reconnected) void this.#catchUpAll();
        resolve?.();
        resolve = undefined;
        reject = undefined;
      }
      void this.#handle(frame);
    };
    ws.onclose = (ev) => {
      clearInterval(this.#heartbeat);
      if (this.#ws !== ws) return;
      this.#ws = undefined;
      if (this.#stopped) return;
      if (ev.code === 4003) {
        // Access removed: reconnecting cannot help.
        this.#setState("closed");
        const err = new ParleyError(403, undefined, ev.reason || "access removed");
        this.#o.onError?.(err);
        reject?.(err);
        return;
      }
      if (ev.code === 4001) this.#token = undefined; // get a new token before the next attempt
      if (!authed && reject && this.#attempt >= 3) {
        reject(new Error(`socket closed with ${ev.code} ${ev.reason}`));
        reject = undefined;
        resolve = undefined;
      }
      this.#scheduleReconnect(resolve, reject);
    };
    ws.onerror = (ev) => this.#o.onError?.(ev);
  }

  #scheduleReconnect(resolve?: () => void, reject?: (e: unknown) => void): void {
    this.#setState("reconnecting");
    const wait = jitter(Math.min(MIN_BACKOFF * 2 ** this.#attempt, MAX_BACKOFF));
    this.#attempt++;
    clearTimeout(this.#timer);
    this.#timer = setTimeout(() => this.#open(resolve, reject), wait);
  }

  #send(frame: unknown): void {
    if (this.#ws && this.#ws.readyState === 1) this.#ws.send(JSON.stringify(frame));
  }

  async #handle(frame: { type: string; [k: string]: unknown }): Promise<void> {
    const e = frame as unknown as Event;
    switch (frame.type) {
      case "message.new":
      case "message.updated":
      case "message.deleted":
        if (e.message && e.cid) {
          if (!this.store.channel(e.cid)) await this.getChannel(e.cid).catch((err) => this.#o.onError?.(err));
          const ok = this.store.applyMessage(e.cid, e.message, frame.type === "message.new");
          if (!ok) void this.#catchUp(e.cid);
        }
        break;
      case "seq.skip": {
        const s = frame as unknown as SeqSkip;
        this.store.applySkip(s.cid, s.seq);
        break;
      }
      case "message.read":
        if (e.cid && e.user?.id === this.store.snapshot().me?.id) this.store.setRead(e.cid, e.last_read_seq ?? 0);
        break;
      case "channel.created":
      case "channel.visible":
      case "member.added":
        if (e.cid) await this.getChannel(e.cid).catch((err) => this.#o.onError?.(err));
        break;
      case "channel.updated":
      case "channel.truncated":
        if (e.channel) this.store.updateChannel(e.channel);
        if (frame.type === "channel.truncated" && e.cid) await this.getChannel(e.cid).catch(() => undefined);
        break;
      case "channel.deleted":
      case "channel.hidden":
        if (e.cid) this.store.removeChannel(e.cid);
        break;
      case "member.removed":
        if (e.cid && e.member?.user.id === this.store.snapshot().me?.id) this.store.removeChannel(e.cid);
        else if (e.cid) await this.getChannel(e.cid).catch(() => undefined);
        break;
      case "member.updated":
        if (e.cid) await this.getChannel(e.cid).catch(() => undefined);
        break;
      case "user.updated":
        if (e.user) this.store.updateParticipant(e.user);
        break;
      case "token.expiring":
        try {
          this.#token = await this.#o.tokenProvider();
          this.#send({ type: "auth.refresh", token: this.#token });
        } catch (err) {
          this.#o.onError?.(err);
        }
        break;
      case "resync.required":
        await this.queryChannels({ limit: 30 }, true).catch((err) => this.#o.onError?.(err));
        await this.#catchUpAll();
        break;
    }
    for (const t of [frame.type, "*"]) for (const fn of this.#handlers.get(t) ?? []) fn(frame);
  }

  /** Loads every message after the channel's last applied seq. */
  async #catchUp(cid: string): Promise<void> {
    if (this.#catchingUp.has(cid)) return;
    this.#catchingUp.add(cid);
    try {
      for (;;) {
        const st = this.store.channel(cid);
        if (!st) return;
        const from = st.lastSeq;
        const res = await this.request<{ items: HistoryItem[] }>("GET", `/v1/channels/${path(cid)}/messages?after=${from}&limit=100`);
        const top = res.items.reduce((max, it) => Math.max(max, it.seq), from);
        this.store.applyHistory(cid, res.items, top);
        if (res.items.length < 100) return;
      }
    } catch (err) {
      this.#o.onError?.(err);
    } finally {
      this.#catchingUp.delete(cid);
    }
  }

  async #catchUpAll(): Promise<void> {
    const snap = this.store.snapshot();
    try {
      const me = await this.request<{ total_unread_count: number }>("GET", "/v1/me");
      this.store.setTotalUnread(me.total_unread_count);
    } catch (err) {
      this.#o.onError?.(err);
    }
    await Promise.all([...snap.channels.keys()].map((cid) => this.#catchUp(cid)));
  }
}

function path(cid: string): string {
  const i = cid.indexOf(":");
  if (i < 0) throw new Error(`channel ID ${cid} is not in type:id form`);
  return encodeURIComponent(cid.slice(0, i)) + "/" + encodeURIComponent(cid.slice(i + 1));
}

function jitter(ms: number): number {
  return Math.round(ms * (0.75 + Math.random() * 0.5));
}

function sleep(ms: number): Promise<void> {
  return new Promise((r) => setTimeout(r, ms));
}

function randomID(): string {
  const c = globalThis.crypto;
  if (c?.randomUUID) return c.randomUUID();
  const b = new Uint8Array(16);
  c.getRandomValues(b);
  return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}
