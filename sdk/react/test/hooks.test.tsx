import { Store, type ChannelItem, type Message, type Notification, type ParleyClient } from "@parley/client";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it } from "vitest";
import { ParleyProvider, useChannel, useChannels, useInbox, useMessages, useNotifications, useThread, useTyping } from "../src/index.ts";

const ana = { id: "ana", name: "Ana", level: "full" as const };
const ben = { id: "ben", name: "Ben", level: "full" as const };

function message(seq: number, text: string, extra: Partial<Message> = {}): Message {
  const at = new Date(Date.UTC(2026, 0, 1, 0, 0, seq)).toISOString();
  return {
    id: `m${seq}`,
    cid: "messaging:t1",
    seq,
    type: "regular",
    text,
    user: ben,
    mentioned_users: [],
    attachments: [],
    custom: {},
    revision: 1,
    reply_count: 0,
    reaction_counts: {},
    own_reactions: [],
    thread_participants: [],
    created_at: at,
    updated_at: at,
    ...extra,
  } as Message;
}

function notification(id: string, title: string): Notification {
  return { id, category: "billing", title, body: "", data: {}, created_at: "2026-01-01T00:00:00Z", expires_at: "2026-04-01T00:00:00Z" };
}

function item(cid: string, lastSeq: number): ChannelItem {
  const [type, id] = cid.split(":") as [string, string];
  return {
    channel: {
      cid,
      type,
      id,
      name: id,
      created_at: "",
      updated_at: "",
      custom: {},
      frozen: false,
      slow_mode_s: 0,
      last_seq: lastSeq,
      member_count: 2,
      record: false,
    },
    members: [
      { user: ana, channel_role: "member", joined_at: "" },
      { user: ben, channel_role: "member", joined_at: "" },
    ],
    unread_count: 0,
    unread_mentions: 0,
  };
}

/** A fake client: the real store, with network calls that answer from fixed data and record sends. */
function fakeClient() {
  const store = new Store();
  store.setMe(ana, 0);
  const history = [message(1, "one"), message(2, "two"), message(3, "reply", { parent_id: "m1" })];
  const sent: { cid: string; text?: string; parent_id?: string }[] = [];
  const stateHandlers = new Set<(s: string) => void>();
  const client = {
    store,
    state: "open",
    onState(fn: (s: string) => void) {
      stateHandlers.add(fn);
      return () => stateHandlers.delete(fn);
    },
    async getChannel(cid: string) {
      const it = item(cid, 3);
      store.upsertItems([it]);
      return it;
    },
    async loadHistory(cid: string) {
      const items = history
        .filter((m) => !m.parent_id)
        .reverse()
        .map((m) => ({ type: "message", seq: m.seq, message: m }));
      store.applyHistory(cid, items);
      return items;
    },
    async loadReplies(parentId: string) {
      const list = history.filter((m) => m.parent_id === parentId);
      for (const m of list) store.applyMessage(m.cid, m, false);
      return list;
    },
    async loadNotifications() {
      store.setNotifications([notification("n1", "First")], undefined, false);
      store.setNotificationCounts(1, 1);
      return [];
    },
    async markNotificationsRead(ids: string[] | "all") {
      if (ids === "all") store.readNotification(undefined);
      else for (const id of ids) store.readNotification(id);
    },
    sendMessage(cid: string, input: { text?: string; parent_id?: string }) {
      sent.push({ cid, ...input });
      const m = message(10 + sent.length, input.text ?? "", { user: ana, parent_id: input.parent_id });
      return { clientMsgId: "c", done: Promise.resolve(m).then((x) => (store.applyMessage(cid, x, true), x)) };
    },
  };
  const setState = (s: string) => {
    client.state = s;
    for (const fn of stateHandlers) fn(s);
  };
  return { client: client as unknown as ParleyClient, store, sent, setState };
}

function wrapper(client: ParleyClient) {
  return ({ children }: { children: ReactNode }) => <ParleyProvider client={client}>{children}</ParleyProvider>;
}

describe("@parley/react", () => {
  it("SCN-UX-004 useChannels lists channels and follows new activity", async () => {
    const { client, store } = fakeClient();
    store.upsertItems([item("messaging:a", 0), item("messaging:b", 0)], true);
    const { result } = renderHook(() => useChannels(), { wrapper: wrapper(client) });
    expect(result.current.map((c) => c.cid)).toEqual(["messaging:a", "messaging:b"]);
    act(() => {
      store.applyMessage("messaging:b", message(1, "new", { cid: "messaging:b" }), true);
    });
    await waitFor(() => expect(result.current.map((c) => c.cid)).toEqual(["messaging:b", "messaging:a"]));
  });

  it("SCN-UX-004 useChannel loads a channel the store does not have", async () => {
    const { client } = fakeClient();
    const { result } = renderHook(() => useChannel("messaging:t1"), { wrapper: wrapper(client) });
    await waitFor(() => expect(result.current.channel?.channel.name).toBe("t1"));
  });

  it("SCN-UX-004 useMessages loads history, sends and updates on message events", async () => {
    const { client, store, sent } = fakeClient();
    const { result } = renderHook(() => useMessages("messaging:t1"), { wrapper: wrapper(client) });
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.messages.map((m) => m.text)).toEqual(["one", "two"]);
    act(() => {
      store.applyMessage("messaging:t1", message(4, "four"), true);
    });
    await waitFor(() => expect(result.current.messages.map((m) => m.text)).toEqual(["one", "two", "four"]));
    await act(() => result.current.send("hello"));
    expect(sent).toEqual([{ cid: "messaging:t1", text: "hello", attachments: undefined }]);
    expect(result.current.messages.at(-1)?.text).toBe("hello");
  });

  it("SCN-UX-004 useThread loads replies and adds new ones", async () => {
    const { client, store } = fakeClient();
    await client.getChannel("messaging:t1");
    await client.loadHistory("messaging:t1");
    const { result } = renderHook(() => useThread("messaging:t1", "m1"), { wrapper: wrapper(client) });
    await waitFor(() => expect(result.current.replies.map((m) => m.text)).toEqual(["reply"]));
    expect(result.current.parent?.text).toBe("one");
    act(() => {
      store.applyMessage("messaging:t1", message(5, "second reply", { parent_id: "m1" }), true);
    });
    await waitFor(() => expect(result.current.replies.map((m) => m.text)).toEqual(["reply", "second reply"]));
  });

  it("SCN-UX-004 useTyping shows other members who type, not the user", async () => {
    const { client, store } = fakeClient();
    await client.getChannel("messaging:t1");
    const { result } = renderHook(() => useTyping("messaging:t1"), { wrapper: wrapper(client) });
    expect(result.current).toEqual([]);
    act(() => {
      store.setTyping("messaging:t1", ben, "", true);
      store.setTyping("messaging:t1", ana, "", true);
    });
    await waitFor(() => expect(result.current.map((p) => p.id)).toEqual(["ben"]));
    act(() => store.setTyping("messaging:t1", ben, "", false));
    await waitFor(() => expect(result.current).toEqual([]));
  });

  it("SCN-UX-004 useInbox follows the unread total and the connection state", async () => {
    const { client, store, setState } = fakeClient();
    function Badge() {
      const { me, totalUnread, connection } = useInbox();
      return <span data-testid="b">{`${me?.name} ${totalUnread} ${connection}`}</span>;
    }
    const view = render(
      <ParleyProvider client={client}>
        <Badge />
      </ParleyProvider>,
    );
    expect(view.getByTestId("b").textContent).toBe("Ana 0 open");
    act(() => {
      store.setTotalUnread(3);
      setState("reconnecting");
    });
    await waitFor(() => expect(view.getByTestId("b").textContent).toBe("Ana 3 reconnecting"));
  });

  it("SCN-UX-004 useNotifications loads notifications and updates on notification events", async () => {
    const { client, store } = fakeClient();
    const { result } = renderHook(() => useNotifications(), { wrapper: wrapper(client) });
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.notifications.map((n) => n.title)).toEqual(["First"]);
    expect(result.current.unseen).toBe(1);
    act(() => store.addNotification(notification("n2", "Second")));
    await waitFor(() => expect(result.current.notifications.map((n) => n.title)).toEqual(["Second", "First"]));
    expect(result.current.unread).toBe(2);
    await act(() => result.current.markRead(["n2"]));
    expect(result.current.unread).toBe(1);
    act(() => store.removeNotification("n1"));
    await waitFor(() => expect(result.current.notifications.map((n) => n.id)).toEqual(["n2"]));
  });
});
