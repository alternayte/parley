import type { ChannelState, ConnectionState, Notification, Participant, StoreSnapshot, StoredMessage } from "@parley/client";
import { useCallback, useEffect, useState, useSyncExternalStore } from "react";
import { useParley } from "./context.ts";

type Store = ReturnType<typeof useParley>["store"];

// The store mutates its maps in place, so a version number tells React that something changed.
const versions = new WeakMap<Store, { n: number; subscribe: (fn: () => void) => () => void }>();

function version(store: Store) {
  let v = versions.get(store);
  if (!v) {
    const entry = {
      n: 0,
      subscribe: (fn: () => void) =>
        store.subscribe(() => {
          entry.n++;
          fn();
        }),
    };
    versions.set(store, entry);
    v = entry;
  }
  return v;
}

/** Re-renders on every store change and returns the snapshot. */
function useSnapshot(): StoreSnapshot {
  const client = useParley();
  const v = version(client.store);
  useSyncExternalStore(
    v.subscribe,
    () => v.n,
    () => v.n,
  );
  return client.store.snapshot();
}

/** The channels of the user, newest activity first. */
export function useChannels(): ChannelState[] {
  const snap = useSnapshot();
  return snap.order.map((cid) => snap.channels.get(cid)).filter((c): c is ChannelState => !!c);
}

/** One channel. It loads the channel when the store does not have it yet. */
export function useChannel(cid: string): { channel?: ChannelState; error?: unknown } {
  const client = useParley();
  const snap = useSnapshot();
  const [error, setError] = useState<unknown>();
  const st = snap.channels.get(cid);
  useEffect(() => {
    if (!client.store.channel(cid)) client.getChannel(cid).catch(setError);
  }, [client, cid]);
  return { channel: st, error };
}

export interface MessagesState {
  /** Messages of the channel, oldest first, without thread replies (except those also shown in the channel). */
  messages: StoredMessage[];
  loading: boolean;
  hasMore: boolean;
  error?: unknown;
  loadOlder: () => Promise<void>;
  send: (text: string, attachments?: { upload_id?: string; url?: string }[]) => Promise<void>;
}

const pageSize = 50;

/** The messages of a channel. It loads the newest page on mount. */
export function useMessages(cid: string): MessagesState {
  const client = useParley();
  const snap = useSnapshot();
  const [loading, setLoading] = useState(true);
  const [hasMore, setHasMore] = useState(true);
  const [error, setError] = useState<unknown>();
  useEffect(() => {
    let live = true;
    setLoading(true);
    (async () => {
      if (!client.store.channel(cid)) await client.getChannel(cid);
      const items = await client.loadHistory(cid, { limit: pageSize });
      if (live) setHasMore(items.length === pageSize);
    })()
      .catch((e) => live && setError(e))
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, [client, cid]);
  const st = snap.channels.get(cid);
  const messages = (st?.messages ?? []).filter((m) => !m.parent_id || m.show_in_channel);
  const oldest = messages.find((m) => m.seq > 0)?.seq;
  const loadOlder = useCallback(async () => {
    if (!oldest) return;
    const items = await client.loadHistory(cid, { before: oldest, limit: pageSize });
    setHasMore(items.length === pageSize);
  }, [client, cid, oldest]);
  const send = useCallback(
    async (text: string, attachments?: { upload_id?: string; url?: string }[]) => {
      await client.sendMessage(cid, { text, attachments }).done;
    },
    [client, cid],
  );
  return { messages, loading, hasMore, error, loadOlder, send };
}

export interface ThreadState {
  parent?: StoredMessage;
  replies: StoredMessage[];
  loading: boolean;
  error?: unknown;
  reply: (text: string) => Promise<void>;
}

/** A thread: its parent and replies. It loads the replies on mount. */
export function useThread(cid: string, parentId: string): ThreadState {
  const client = useParley();
  const snap = useSnapshot();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<unknown>();
  useEffect(() => {
    let live = true;
    setLoading(true);
    client
      .loadReplies(parentId, { limit: 100 })
      .catch((e) => live && setError(e))
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, [client, parentId]);
  const all = snap.channels.get(cid)?.messages ?? [];
  const reply = useCallback(
    async (text: string) => {
      await client.sendMessage(cid, { text, parent_id: parentId }).done;
    },
    [client, cid, parentId],
  );
  return { parent: all.find((m) => m.id === parentId), replies: all.filter((m) => m.parent_id === parentId), loading, error, reply };
}

/** The people who type in a channel (or in a thread with parentId) now, without the user. */
export function useTyping(cid: string, parentId = ""): Participant[] {
  const snap = useSnapshot();
  const st = snap.channels.get(cid);
  if (!st) return [];
  return [...st.typing.values()].filter((t) => t.parentId === parentId && t.user.id !== snap.me?.id).map((t) => t.user);
}

export interface InboxState {
  me?: Participant;
  totalUnread: number;
  connection: ConnectionState;
}

/** The user, the unread total of all channels and the connection state. */
export function useInbox(): InboxState {
  const client = useParley();
  const snap = useSnapshot();
  const [connection, setConnection] = useState<ConnectionState>(client.state);
  useEffect(() => {
    setConnection(client.state);
    return client.onState(setConnection);
  }, [client]);
  return { me: snap.me, totalUnread: snap.totalUnread, connection };
}

export interface NotificationsState {
  /** The loaded notifications, newest first. */
  notifications: Notification[];
  unseen: number;
  unread: number;
  loading: boolean;
  error?: unknown;
  /** Loads the next page, when the server has one. */
  loadMore?: () => Promise<void>;
  markRead: (ids: string[] | "all") => Promise<void>;
  markSeen: () => Promise<void>;
  remove: (id: string) => Promise<void>;
}

/** The user's in-app notifications. It loads the first page and follows notification events. */
export function useNotifications(q: { category?: string; unread?: boolean } = {}): NotificationsState {
  const client = useParley();
  const snap = useSnapshot();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<unknown>();
  const { category, unread } = q;
  useEffect(() => {
    let live = true;
    setLoading(true);
    client
      .loadNotifications({ category, unread, limit: 30 })
      .catch((err) => live && setError(err))
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, [client, category, unread]);
  const st = snap.notifications;
  const next = st.next;
  const loadMore = useCallback(async () => {
    if (next) await client.loadNotifications({ category, unread, cursor: next, limit: 30 });
  }, [client, category, unread, next]);
  return {
    notifications: st.items,
    unseen: st.unseen,
    unread: st.unread,
    loading,
    error,
    loadMore: next ? loadMore : undefined,
    markRead: (ids) => client.markNotificationsRead(ids),
    markSeen: () => client.markNotificationsSeen("all"),
    remove: (id) => client.deleteNotification(id),
  };
}
