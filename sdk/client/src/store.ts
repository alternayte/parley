import type { Channel, ChannelItem, Member, Membership, Message, Notification, Participant } from "./gen/types.gen.ts";

/** A message in the store. A pending message has no seq yet; a failed one stopped retrying. */
export type StoredMessage = Message & { status: "sent" | "pending" | "failed" };

/** The state of one channel as this client knows it. */
export interface ChannelState {
  cid: string;
  channel: Channel;
  membership?: Membership;
  members: Member[];
  unreadCount: number;
  unreadMentions: number;
  lastVisibleAt?: string;
  /** Messages in the channel, oldest first, thread replies included. Pending sends come last. */
  messages: StoredMessage[];
  /** The highest seq this client has applied without a gap. */
  lastSeq: number;
  /** Seqs that the viewer may not see (seq.skip). */
  skipped: Set<number>;
  /** Members who type now, keyed by user ID (or handle). The value is the thread parent ID, or "" in the channel. */
  typing: Map<string, { user: Participant; parentId: string }>;
}

/** The in-app notifications that this client knows, newest first, and the inbox counts. */
export interface NotificationState {
  items: Notification[];
  /** The cursor of the next page, if the server has more. */
  next?: string;
  unseen: number;
  unread: number;
}

export interface StoreSnapshot {
  me?: Participant;
  totalUnread: number;
  notifications: NotificationState;
  channels: ReadonlyMap<string, ChannelState>;
  /** Channel IDs in list order: newest activity first. */
  order: readonly string[];
}

type Listener = (s: StoreSnapshot) => void;

/** A normalized store of channels, members and messages. It works without a UI framework. */
export class Store {
  #channels = new Map<string, ChannelState>();
  #order: string[] = [];
  #me?: Participant;
  #totalUnread = 0;
  #notifications: NotificationState = { items: [], unseen: 0, unread: 0 };
  #listeners = new Set<Listener>();
  #scheduled = false;

  /** Calls fn after each change, at most once per microtask. Returns the unsubscribe function. */
  subscribe(fn: Listener): () => void {
    this.#listeners.add(fn);
    return () => this.#listeners.delete(fn);
  }

  snapshot(): StoreSnapshot {
    return {
      me: this.#me,
      totalUnread: this.#totalUnread,
      notifications: this.#notifications,
      channels: this.#channels,
      order: this.#order,
    };
  }

  channel(cid: string): ChannelState | undefined {
    return this.#channels.get(cid);
  }

  setMe(me: Participant, totalUnread?: number): void {
    this.#me = me;
    if (totalUnread !== undefined) this.#totalUnread = totalUnread;
    this.#emit();
  }

  setTotalUnread(n: number): void {
    this.#totalUnread = n;
    this.#emit();
  }

  /** Sets the inbox counts of notifications. */
  setNotificationCounts(unseen: number, unread: number): void {
    this.#notifications = { ...this.#notifications, unseen, unread };
    this.#emit();
  }

  /** Puts a page of notifications in the list: the first page replaces it, a later page adds to its end. */
  setNotifications(items: Notification[], next: string | undefined, append: boolean): void {
    const known = append ? this.#notifications.items : [];
    const seen = new Set(known.map((n) => n.id));
    this.#notifications = { ...this.#notifications, items: [...known, ...items.filter((n) => !seen.has(n.id))], next };
    this.#emit();
  }

  /** Adds a new notification at the top. */
  addNotification(n: Notification): void {
    if (this.#notifications.items.some((x) => x.id === n.id)) return;
    const st = this.#notifications;
    this.#notifications = { ...st, items: [n, ...st.items], unseen: st.unseen + 1, unread: st.unread + 1 };
    this.#emit();
  }

  /** Marks one notification read, or all of them when id is undefined. */
  readNotification(id: string | undefined, at = new Date().toISOString()): void {
    const st = this.#notifications;
    let changed = 0;
    const items = st.items.map((n) => {
      if ((id === undefined || n.id === id) && !n.read_at) {
        changed++;
        return { ...n, read_at: at, seen_at: n.seen_at ?? at };
      }
      return n;
    });
    const unread = id === undefined ? 0 : Math.max(0, st.unread - changed);
    const unseen = id === undefined ? 0 : Math.min(st.unseen, unread);
    this.#notifications = { ...st, items, unread, unseen };
    this.#emit();
  }

  /** Marks every notification seen: the unseen count becomes 0. */
  seeNotifications(at = new Date().toISOString()): void {
    const st = this.#notifications;
    this.#notifications = { ...st, items: st.items.map((n) => (n.seen_at ? n : { ...n, seen_at: at })), unseen: 0 };
    this.#emit();
  }

  /** Removes a notification. */
  removeNotification(id: string): void {
    const st = this.#notifications;
    const gone = st.items.find((n) => n.id === id);
    if (!gone) return;
    this.#notifications = {
      ...st,
      items: st.items.filter((n) => n.id !== id),
      unread: gone.read_at ? st.unread : Math.max(0, st.unread - 1),
      unseen: gone.read_at || gone.seen_at ? st.unseen : Math.max(0, st.unseen - 1),
    };
    this.#emit();
  }

  /** Adds or replaces channels from a channel list or a channel read. */
  upsertItems(items: ChannelItem[], replaceOrder = false): void {
    for (const it of items) {
      const cur = this.#channels.get(it.channel.cid);
      const st: ChannelState = cur ?? {
        cid: it.channel.cid,
        channel: it.channel,
        members: [],
        unreadCount: 0,
        unreadMentions: 0,
        messages: [],
        lastSeq: it.channel.last_seq, // this read is current up to here
        skipped: new Set(),
        typing: new Map(),
      };
      st.channel = it.channel;
      st.membership = it.membership;
      st.members = it.members ?? [];
      st.unreadCount = it.unread_count;
      st.unreadMentions = it.unread_mentions;
      st.lastVisibleAt = it.last_visible_at;
      if (it.last_message && !st.messages.some((m) => m.id === it.last_message!.id)) {
        // The last message alone says nothing about earlier seqs: history fills them.
        insertMessage(st, { ...it.last_message, status: "sent" }, false);
      }
      this.#channels.set(st.cid, st);
    }
    if (replaceOrder) this.#order = items.map((i) => i.channel.cid);
    else for (const it of items) if (!this.#order.includes(it.channel.cid)) this.#order.push(it.channel.cid);
    this.#emit();
  }

  removeChannel(cid: string): void {
    this.#channels.delete(cid);
    this.#order = this.#order.filter((c) => c !== cid);
    this.#emit();
  }

  /** Applies a history page (newest first, as the API returns it). */
  applyHistory(cid: string, items: { type: string; seq: number; message?: Message }[], contiguousFrom?: number): void {
    const st = this.#channels.get(cid);
    if (!st) return;
    for (const it of items) {
      if (it.type === "seq.skip") st.skipped.add(it.seq);
      else if (it.message) insertMessage(st, { ...it.message, status: "sent" }, true);
    }
    if (contiguousFrom !== undefined) advance(st, contiguousFrom);
    this.#emit();
  }

  /** Applies a message.new, message.updated or message.deleted event. Returns false when a seq gap shows. */
  applyMessage(cid: string, m: Message, isNew: boolean): boolean {
    const st = this.#channels.get(cid);
    if (!st) return true;
    const known = st.messages.some((x) => x.id === m.id);
    insertMessage(st, { ...m, status: "sent" }, true);
    if (isNew && !known && m.parent_id) {
      // The server changes the parent's reply count and participants with the reply, without an event of its own.
      const parent = st.messages.find((x) => x.id === m.parent_id);
      if (parent) {
        parent.reply_count++;
        if (m.user && !parent.thread_participants?.some((p) => p.id === m.user!.id)) {
          parent.thread_participants = [...(parent.thread_participants ?? []), m.user];
        }
      }
    }
    if (isNew && !known && this.#counts(st, m)) {
      // The dispatcher counts the same message on the server; this keeps the view current until the next read.
      st.unreadCount++;
      if (!st.membership?.muted) this.#totalUnread++;
    }
    const gap = isNew && m.seq > st.lastSeq + 1;
    if (!gap) advance(st, st.lastSeq);
    if (isNew && cid !== this.#order[0]) this.#order = [cid, ...this.#order.filter((c) => c !== cid)];
    this.#emit();
    return !gap;
  }

  #counts(st: ChannelState, m: Message): boolean {
    return (
      m.user?.id !== this.#me?.id &&
      !m.silent &&
      (!m.parent_id || !!m.show_in_channel) &&
      m.seq > (st.membership?.last_read_seq ?? 0) &&
      m.type !== "deleted"
    );
  }

  applySkip(cid: string, seq: number): void {
    const st = this.#channels.get(cid);
    if (!st) return;
    st.skipped.add(seq);
    advance(st, st.lastSeq);
    this.#emit();
  }

  addPending(cid: string, m: StoredMessage): void {
    const st = this.#channels.get(cid);
    if (!st) return;
    st.messages.push(m);
    this.#emit();
  }

  /** Removes a pending or failed send, for example after the name guard stopped it. */
  dropPending(cid: string, clientMsgID: string): void {
    const st = this.#channels.get(cid);
    if (!st) return;
    st.messages = st.messages.filter((x) => !(x.client_msg_id === clientMsgID && x.status !== "sent"));
    this.#emit();
  }

  /** Forgets the messages, members and typing state of a channel: the identities in them are no longer current. */
  dropIdentities(cid: string): void {
    const st = this.#channels.get(cid);
    if (!st) return;
    st.messages = st.messages.filter((m) => m.status !== "sent");
    st.members = [];
    st.typing.clear();
    st.skipped.clear();
    this.#emit();
  }

  markFailed(cid: string, clientMsgID: string): void {
    const st = this.#channels.get(cid);
    const m = st?.messages.find((x) => x.client_msg_id === clientMsgID && x.status === "pending");
    if (m) {
      m.status = "failed";
      this.#emit();
    }
  }

  setRead(cid: string, lastReadSeq: number, totalUnread?: number): void {
    const st = this.#channels.get(cid);
    if (st) {
      st.unreadCount = 0;
      st.unreadMentions = 0;
      if (st.membership) st.membership = { ...st.membership, last_read_seq: lastReadSeq, unread_count: 0, unread_mentions: 0 };
    }
    if (totalUnread !== undefined) this.#totalUnread = totalUnread;
    this.#emit();
  }

  updateChannel(c: Channel): void {
    const st = this.#channels.get(c.cid);
    if (!st) return;
    st.channel = c;
    this.#emit();
  }

  /** Records a typing.start or typing.stop of another member. */
  setTyping(cid: string, user: Participant, parentId: string, typing: boolean): void {
    const st = this.#channels.get(cid);
    if (!st) return;
    if (typing) st.typing.set(user.id, { user, parentId });
    else if (!st.typing.delete(user.id)) return;
    this.#emit();
  }

  /** Records a presence change of a user in every channel where the client sees that user at full. */
  setOnline(userId: string, online: boolean): void {
    const swap = (r: Participant | undefined) => (r && r.id === userId && r.level === "full" ? { ...r, online } : r);
    for (const st of this.#channels.values()) st.members = st.members.map((m) => ({ ...m, user: swap(m.user)! }));
    this.#emit();
  }

  updateParticipant(p: Participant): void {
    const swap = (r: Participant | undefined) => (r && r.id === p.id && r.level === "full" ? { ...r, ...p } : r);
    for (const st of this.#channels.values()) {
      st.members = st.members.map((m) => ({ ...m, user: swap(m.user)! }));
      st.messages = st.messages.map((m) => ({ ...m, user: swap(m.user) }));
    }
    if (this.#me?.id === p.id) this.#me = { ...this.#me, ...p };
    this.#emit();
  }

  #emit(): void {
    if (this.#scheduled) return;
    this.#scheduled = true;
    queueMicrotask(() => {
      this.#scheduled = false;
      const s = this.snapshot();
      for (const fn of this.#listeners) fn(s);
    });
  }
}

/** Puts a sent message in seq order and replaces a pending copy with the same client_msg_id. */
function insertMessage(st: ChannelState, m: StoredMessage, replace: boolean): void {
  if (m.client_msg_id) {
    const i = st.messages.findIndex((x) => x.status !== "sent" && x.client_msg_id === m.client_msg_id);
    if (i >= 0) st.messages.splice(i, 1);
  }
  const at = st.messages.findIndex((x) => x.id === m.id);
  if (at >= 0) {
    if (replace) st.messages[at] = m;
    return;
  }
  let i = st.messages.length;
  while (i > 0) {
    const prev = st.messages[i - 1]!;
    if (prev.status === "sent" && prev.seq < m.seq) break;
    if (prev.status === "sent" && prev.seq === m.seq) break;
    i--;
  }
  st.messages.splice(i, 0, m);
}

/** Moves lastSeq forward over every seq that the store holds or knows as skipped. */
function advance(st: ChannelState, from: number): void {
  const have = new Set(st.messages.filter((m) => m.status === "sent").map((m) => m.seq));
  let s = Math.max(st.lastSeq, from);
  while (have.has(s + 1) || st.skipped.has(s + 1)) s++;
  st.lastSeq = s;
}
