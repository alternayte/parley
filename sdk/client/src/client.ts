import type {
  ChannelItem,
  ChannelPage,
  ConnectionOk,
  DeviceView,
  Event,
  HistoryItem,
  Message,
  Notification,
  NotificationPref,
  Participant,
  Problem,
  SeqSkip,
  UploadView,
  WebPushSubscription,
} from "./gen/types.gen.ts";
import { createClient, type Client } from "./gen/client/index.ts";
import * as api from "./gen/sdk.gen.ts";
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
  /** Uploads of this channel (from uploadFile), or external URLs in channels without a policy. */
  attachments?: { upload_id?: string; url?: string }[];
  /** Policy channels: the parties that may see the message, one of the channel's `policy.audiences`. */
  audience?: string[];
  /** Send a text that the name guard warned about (problem code `name_guard`). */
  confirm_name_guard?: boolean;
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
  #api: Client;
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
  /** The sync cursor: from the last connection.ok or the last sync. */
  #cursor?: string;
  #syncing = false;

  constructor(o: ParleyOptions) {
    this.#o = { ...o, baseUrl: o.baseUrl.replace(/\/+$/, "") };
    this.#api = createClient({ baseUrl: this.#o.baseUrl, fetch: (input) => this.#fetch(input as Request) });
  }

  /** The absolute URL of a server path that a payload holds, such as a preview image from the media proxy. */
  resolveUrl(path: string): string {
    return path.startsWith("/") ? this.#o.baseUrl + path : path;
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
    const me = await this.#call(api.getMe({ client: this.#api }));
    this.store.setMe(me.user, me.total_unread_count);
    this.store.setNotificationCounts(me.unseen_notifications, me.unread_notifications);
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
    const page = await this.#call(
      api.listChannels({
        client: this.#api,
        query: {
          type: q.type,
          cid: q.cid,
          has_unread: q.has_unread === undefined ? undefined : q.has_unread ? "true" : "false",
          member: q.member,
          custom: q.custom ? JSON.stringify(q.custom) : undefined,
          sort: q.sort,
          limit: q.limit,
          cursor: q.cursor,
        },
      }),
    );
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
    const item = await this.#call(
      api.createChannel({
        client: this.#api,
        body: {
          type: input.type,
          id: input.id,
          name: input.name,
          custom: input.custom,
          members: input.members.map((user_id) => ({ user_id })),
        },
      }),
    );
    this.store.upsertItems([item]);
    return item;
  }

  async getChannel(cid: string): Promise<ChannelItem> {
    const item = await this.#call(api.getChannel({ client: this.#api, path: path(cid) }));
    this.store.upsertItems([item]);
    return item;
  }

  /** Signs a policy channel: from now on every member sees the user's name (§9.8). It cannot be undone. */
  async signChannel(cid: string): Promise<ChannelItem> {
    const item = await this.#call(api.signChannel({ client: this.#api, path: path(cid) }));
    this.store.upsertItems([item]);
    return item;
  }

  /** Loads history. Without options it loads the newest page. */
  async loadHistory(cid: string, page: { before?: number; after?: number; around?: number; limit?: number } = {}): Promise<HistoryItem[]> {
    const res = await this.#call(api.getHistory({ client: this.#api, path: path(cid), query: page }));
    const items = res.items ?? [];
    this.store.applyHistory(cid, items);
    return items;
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
      audience: input.audience,
      client_msg_id: clientMsgId,
      revision: 1,
      reply_count: 0,
      thread_participants: [],
      reaction_counts: {},
      own_reactions: [],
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

  /** Uploads a file to a channel. Attach the result to a message with `attachments: [{ upload_id: upload.id }]`. */
  async uploadFile(cid: string, file: Blob, name?: string): Promise<UploadView> {
    const fileName = name ?? (file instanceof File ? file.name : undefined);
    return this.#call(
      api.uploadFile({
        client: this.#api,
        path: path(cid),
        query: fileName ? { name: fileName } : undefined,
        body: file,
        bodySerializer: null,
        headers: { "Content-Type": "application/octet-stream" },
      }),
    );
  }

  /** Downloads an upload as a Blob. The server checks that the user is a member of the upload's channel. */
  async downloadFile(uploadId: string): Promise<Blob> {
    return this.#call(api.downloadFile({ client: this.#api, path: { upload_id: uploadId }, parseAs: "blob" })) as Promise<Blob>;
  }

  async #sendWithRetry(cid: string, body: SendInput & { client_msg_id: string }): Promise<Message> {
    let wait = MIN_BACKOFF;
    for (;;) {
      try {
        const m = await this.#call(api.sendMessage({ client: this.#api, path: path(cid), body }));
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
    const m = await this.#call(api.updateMessage({ client: this.#api, path: { message_id: id }, body: input }));
    this.store.applyMessage(m.cid, m, false);
    return m;
  }

  async deleteMessage(id: string): Promise<Message> {
    const m = await this.#call(api.deleteMessage({ client: this.#api, path: { message_id: id } }));
    this.store.applyMessage(m.cid, m, false);
    return m;
  }

  /** Adds a reaction. With enforceUnique it replaces the user's earlier reactions on the message. */
  async addReaction(messageId: string, type: string, opts: { score?: number; enforceUnique?: boolean } = {}): Promise<Message> {
    const res = await this.#call(
      api.addReaction({
        client: this.#api,
        path: { message_id: messageId },
        body: { type, score: opts.score, enforce_unique: opts.enforceUnique },
      }),
    );
    this.store.applyMessage(res.message.cid, res.message, false);
    return res.message;
  }

  async removeReaction(messageId: string, type: string): Promise<Message> {
    const res = await this.#call(api.removeReaction({ client: this.#api, path: { message_id: messageId }, query: { type } }));
    this.store.applyMessage(res.message.cid, res.message, false);
    return res.message;
  }

  /** Loads the replies of a thread, oldest first, into the store. */
  async loadReplies(parentId: string, page: { after?: number; limit?: number } = {}): Promise<Message[]> {
    const res = await this.#call(api.listReplies({ client: this.#api, path: { message_id: parentId }, query: page }));
    const list = res.messages ?? [];
    for (const m of list) this.store.applyMessage(m.cid, m, false);
    return list;
  }

  /** Marks a channel read up to seq, or to the latest message. */
  async markRead(cid: string, seq?: number): Promise<void> {
    const res = await this.#call(api.markRead({ client: this.#api, path: path(cid), body: seq ? { seq } : {} }));
    this.store.setRead(cid, res.last_read_seq, res.total_unread_count);
  }

  /** Tells the channel's members that the user types. Call it again while the user types; the server ends it after 6 s. */
  startTyping(cid: string, parentId?: string): void {
    this.#send({ type: "typing.start", cid, ...(parentId ? { parent_id: parentId } : {}) });
  }

  /** Tells the channel's members that the user stopped typing. */
  stopTyping(cid: string, parentId?: string): void {
    this.#send({ type: "typing.stop", cid, ...(parentId ? { parent_id: parentId } : {}) });
  }

  /** Mutes a channel: it counts no unread and gives no push. expiration is in seconds; leave it out for no end. */
  async muteChannel(cid: string, expiration?: number): Promise<void> {
    await this.#call(api.mute({ client: this.#api, body: { cid, ...(expiration ? { expiration } : {}) } }));
    await this.getChannel(cid);
    await this.#refreshTotal();
  }

  async unmuteChannel(cid: string): Promise<void> {
    await this.#call(api.unmute({ client: this.#api, query: { cid } }));
    await this.getChannel(cid);
    await this.#refreshTotal();
  }

  /** Mutes a user: their messages give no push. */
  async muteUser(userId: string, expiration?: number): Promise<void> {
    await this.#call(api.mute({ client: this.#api, body: { user_id: userId, ...(expiration ? { expiration } : {}) } }));
  }

  async unmuteUser(userId: string): Promise<void> {
    await this.#call(api.unmute({ client: this.#api, query: { user_id: userId } }));
  }

  /** Blocks a user by real user ID. Their messages then come as seq.skip where the block applies. */
  async blockUser(userId: string): Promise<void> {
    await this.#call(api.block({ client: this.#api, body: { user_id: userId } }));
  }

  async unblockUser(userId: string): Promise<void> {
    await this.#call(api.unblock({ client: this.#api, query: { user_id: userId } }));
  }

  /**
   * Loads a page of the user's notifications, newest first. Without a cursor the page replaces the list in the store;
   * with the cursor of the store it adds the next page. It also reads the inbox counts.
   */
  async loadNotifications(q: { category?: string; unread?: boolean; cursor?: string; limit?: number } = {}): Promise<Notification[]> {
    const [page, inbox] = await Promise.all([
      this.#call(api.listNotifications({ client: this.#api, query: q })),
      q.cursor ? undefined : this.#call(api.getMe({ client: this.#api })),
    ]);
    this.store.setNotifications(page.notifications ?? [], page.next || undefined, Boolean(q.cursor));
    if (inbox) this.store.setNotificationCounts(inbox.unseen_notifications, inbox.unread_notifications);
    return page.notifications ?? [];
  }

  /** Marks notifications read: the given IDs, or every notification of the user. */
  async markNotificationsRead(ids: string[] | "all"): Promise<void> {
    const body = ids === "all" ? { all: true } : { ids };
    await this.#call(api.markNotificationsRead({ client: this.#api, body }));
    if (ids === "all") this.store.readNotification(undefined);
    else for (const id of ids) this.store.readNotification(id);
  }

  /** Marks notifications seen, for example when the user opens the list. They stay unread. */
  async markNotificationsSeen(ids: string[] | "all" = "all"): Promise<void> {
    const body = ids === "all" ? { all: true } : { ids };
    await this.#call(api.markNotificationsSeen({ client: this.#api, body }));
    if (ids === "all") this.store.seeNotifications();
    else {
      const me = await this.#call(api.getMe({ client: this.#api }));
      this.store.setNotificationCounts(me.unseen_notifications, me.unread_notifications);
    }
  }

  async deleteNotification(id: string): Promise<void> {
    await this.#call(api.deleteNotification({ client: this.#api, path: { notification_id: id } }));
    this.store.removeNotification(id);
  }

  /** The user's stored notification preferences. A category that the list does not name has every channel on. */
  async getNotificationPreferences(): Promise<NotificationPref[]> {
    return (await this.#call(api.getNotificationPreferences({ client: this.#api }))).preferences ?? [];
  }

  /** Stores preferences for the listed categories. Use the category "messages" for chat message push and email. */
  async setNotificationPreferences(preferences: NotificationPref[]): Promise<NotificationPref[]> {
    return (await this.#call(api.setNotificationPreferences({ client: this.#api, body: { preferences } }))).preferences ?? [];
  }

  /**
   * Registers this device for push. For APNs and FCM pass the device token; for Web Push pass the browser's
   * PushSubscription (its toJSON() value). providerName picks a provider when the app has several of one kind.
   */
  async registerDevice(
    input:
      | { kind: "apns" | "fcm"; token: string; providerName?: string }
      | { kind: "webpush"; subscription: WebPushSubscription; providerName?: string },
  ): Promise<DeviceView> {
    const body =
      input.kind === "webpush"
        ? { kind: input.kind, subscription: input.subscription, provider_name: input.providerName }
        : { kind: input.kind, token: input.token, provider_name: input.providerName };
    return this.#call(api.registerDevice({ client: this.#api, body }));
  }

  /** The user's registered devices. Tokens show only their last four characters. */
  async listDevices(): Promise<DeviceView[]> {
    return (await this.#call(api.listDevices({ client: this.#api }))).devices ?? [];
  }

  /** Removes a device, for example at sign-out, so that it gets no more push. */
  async removeDevice(id: string): Promise<void> {
    await this.#call(api.removeDevice({ client: this.#api, path: { device_id: id } }));
  }

  /** The VAPID public key of the app, for PushManager.subscribe({ applicationServerKey }). */
  async webPushKey(): Promise<string> {
    return (await this.#call(api.getWebPushKey({ client: this.#api }))).public_key;
  }

  /** Sets which messages of a channel give this user a push and a digest line: all, mentions or none. */
  async setNotifyLevel(cid: string, level: "all" | "mentions" | "none"): Promise<void> {
    await this.#call(api.setNotifyLevel({ client: this.#api, path: path(cid), body: { level } }));
  }

  async #refreshTotal(): Promise<void> {
    const me = await this.#call(api.getMe({ client: this.#api }));
    this.store.setTotalUnread(me.total_unread_count);
  }

  /** Runs one generated API call and returns its data, or throws ParleyError or NetworkError. */
  async #call<T>(p: Promise<{ data?: T; error?: unknown; response?: Response }>): Promise<T> {
    const r = await p;
    if (r.error !== undefined) {
      if (r.error instanceof NetworkError) throw r.error;
      throw new ParleyError(r.response?.status ?? 0, r.error as Problem);
    }
    return r.data as T;
  }

  /** The fetch of the generated client: adds the API key and the current token. A 401 gets one new token and one retry. */
  async #fetch(req: Request): Promise<Response> {
    for (let attempt = 0; ; attempt++) {
      const token = await this.#currentToken(attempt > 0);
      const r = req.clone();
      r.headers.set("Parley-Api-Key", this.#o.apiKey);
      r.headers.set("Authorization", "Bearer " + token);
      let res: Response;
      try {
        res = await (this.#o.fetch ?? fetch)(r);
      } catch (err) {
        throw new NetworkError(err instanceof Error ? err.message : String(err));
      }
      if (res.status === 401 && attempt === 0) continue;
      return res;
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
        const missedFrom = this.#cursor;
        this.#cursor = ok.cursor;
        if (reconnected && missedFrom) void this.#sync([...this.store.snapshot().channels.keys()], missedFrom);
        else if (reconnected) void this.#catchUpAll();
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
          if (!ok && !this.#syncing) void this.#sync([e.cid], this.#cursor);
        }
        break;
      case "reaction.new":
      case "reaction.deleted":
        if (e.message && e.cid) this.store.applyMessage(e.cid, e.message, false);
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
      case "channel.stage_changed":
        // Identities change with the stage, a signature or a policy upgrade: drop what the store holds and read again.
        if (e.cid && this.store.channel(e.cid)) {
          this.store.dropIdentities(e.cid);
          await this.getChannel(e.cid).catch((err) => this.#o.onError?.(err));
          await this.loadHistory(e.cid, { limit: 50 }).catch((err) => this.#o.onError?.(err));
        }
        break;
      case "user.updated":
        if (e.user) this.store.updateParticipant(e.user);
        break;
      case "user.presence.changed":
        if (e.user && typeof e.online === "boolean") this.store.setOnline(e.user.id, e.online);
        break;
      case "typing.start":
      case "typing.stop":
        if (e.cid && e.user) this.store.setTyping(e.cid, e.user, e.parent_id ?? "", frame.type === "typing.start");
        break;
      case "notification.new":
        if (e.notification) this.store.addNotification(e.notification);
        break;
      case "notification.read":
        this.store.readNotification(e.all ? undefined : e.notification_id);
        break;
      case "notification.deleted":
        if (e.notification_id) this.store.removeNotification(e.notification_id);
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

  /** Applies the events that the client missed since cursor in the channels (POST /v1/sync, at most 100 per call). */
  async #sync(cids: string[], cursor?: string): Promise<void> {
    if (!cursor) {
      await Promise.all(cids.map((cid) => this.#catchUp(cid)));
      return;
    }
    this.#syncing = true;
    try {
      let next = cursor;
      for (let i = 0; i < Math.max(cids.length, 1); i += 100) {
        const res = await this.#call(api.sync({ client: this.#api, body: { channel_cids: cids.slice(i, i + 100), cursor } }));
        for (const e of res.events ?? []) await this.#handle(e as unknown as { type: string; [k: string]: unknown });
        next = res.cursor;
      }
      this.#cursor = next;
      // Events of a channel that the store did not know yet, or a gap that sync could not close: read the history.
      for (const cid of cids) {
        const st = this.store.channel(cid);
        if (st && st.lastSeq < st.channel.last_seq) await this.#catchUp(cid);
      }
      await this.#refreshTotal();
    } catch (err) {
      if (err instanceof ParleyError && err.code === "resync_required") {
        await this.queryChannels({ limit: 30 }, true).catch((e) => this.#o.onError?.(e));
        await this.#catchUpAll();
      } else {
        this.#o.onError?.(err);
      }
    } finally {
      this.#syncing = false;
    }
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
        const res = await this.#call(api.getHistory({ client: this.#api, path: path(cid), query: { after: from, limit: 100 } }));
        const items = res.items ?? [];
        const top = items.reduce((max, it) => Math.max(max, it.seq), from);
        this.store.applyHistory(cid, items, top);
        if (items.length < 100) return;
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
      const me = await this.#call(api.getMe({ client: this.#api }));
      this.store.setTotalUnread(me.total_unread_count);
      this.store.setNotificationCounts(me.unseen_notifications, me.unread_notifications);
    } catch (err) {
      this.#o.onError?.(err);
    }
    await Promise.all([...snap.channels.keys()].map((cid) => this.#catchUp(cid)));
  }
}

function path(cid: string): { type: string; id: string } {
  const i = cid.indexOf(":");
  if (i < 0) throw new Error(`channel ID ${cid} is not in type:id form`);
  return { type: cid.slice(0, i), id: cid.slice(i + 1) };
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
