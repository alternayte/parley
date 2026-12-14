import type { ParleyClient } from "@parley/client";
import type { JSX } from "preact";
import { useEffect, useState } from "preact/hooks";
import { ChannelView, channelName } from "./Channel.tsx";
import { useConnection, useRuntime, useStore, useT } from "./hooks.ts";
import { NotificationList } from "./Notifications.tsx";
import { Avatar, formatTime } from "./text.tsx";

/** The two tabs of the inbox: conversations and notifications (§15.2). */
function Tabs({
  client,
  tab,
  onTab,
}: {
  client: ParleyClient;
  tab: "chats" | "notifications";
  onTab: (t: "chats" | "notifications") => void;
}): JSX.Element {
  const t = useT();
  const snap = useStore(client);
  const unseen = snap.notifications.unseen;
  const keys = (e: KeyboardEvent) => {
    if (e.key === "ArrowRight" || e.key === "ArrowLeft") {
      const next = tab === "chats" ? "notifications" : "chats";
      onTab(next);
      (e.currentTarget as HTMLElement).parentElement?.querySelector<HTMLElement>(`[data-tab=${next}]`)?.focus();
    }
  };
  return (
    <div class="pl-tabs" role="tablist" aria-label={t("inbox.tabs")}>
      <button
        type="button"
        role="tab"
        data-tab="chats"
        aria-selected={tab === "chats"}
        tabIndex={tab === "chats" ? 0 : -1}
        onClick={() => onTab("chats")}
        onKeyDown={keys}
      >
        {t("tabs.chats")}
        {snap.totalUnread > 0 && (
          <span class="pl-badge" aria-label={t("unread", { n: snap.totalUnread })}>
            {snap.totalUnread}
          </span>
        )}
      </button>
      <button
        type="button"
        role="tab"
        data-tab="notifications"
        aria-selected={tab === "notifications"}
        tabIndex={tab === "notifications" ? 0 : -1}
        onClick={() => onTab("notifications")}
        onKeyDown={keys}
      >
        {t("tabs.notifications")}
        {unseen > 0 && (
          <span class="pl-badge" aria-label={t("notifications.new", { n: unseen })}>
            {unseen}
          </span>
        )}
      </button>
    </div>
  );
}

export function Inbox({ client, initial }: { client: ParleyClient; initial?: string }): JSX.Element {
  const t = useT();
  const { locale } = useRuntime();
  const snap = useStore(client);
  const [open, setOpen] = useState<string | undefined>(initial);
  const [tab, setTab] = useState<"chats" | "notifications">("chats");
  useEffect(() => {
    if (initial) setOpen(initial);
  }, [initial]);
  const myId = snap.me?.id;
  if (tab === "notifications") {
    return (
      <div class="pl-inbox pl-inbox-ntf">
        <Tabs client={client} tab={tab} onTab={setTab} />
        <ConnectionState client={client} />
        <div role="tabpanel" class="pl-ntf-pane">
          <NotificationList client={client} />
        </div>
      </div>
    );
  }
  return (
    <div class="pl-inbox" data-open={open ? "true" : "false"}>
      <nav class="pl-list" aria-label={t("inbox.label")}>
        <Tabs client={client} tab={tab} onTab={setTab} />
        <ConnectionState client={client} />
        {snap.order.length === 0 && <p class="pl-note">{t("inbox.empty")}</p>}
        <ul>
          {snap.order.map((cid) => {
            const st = snap.channels.get(cid);
            if (!st) return null;
            const name = channelName(st, myId);
            const last = [...st.messages].reverse().find((m) => !m.parent_id || m.show_in_channel);
            const lastText = last
              ? last.type === "deleted"
                ? t("message.deleted")
                : last.erased
                  ? t("message.erased")
                  : last.text || (last.attachments?.[0]?.name ?? "")
              : "";
            return (
              <li key={cid}>
                <button
                  type="button"
                  class="pl-item"
                  aria-current={open === cid ? "true" : "false"}
                  data-cid={cid}
                  onClick={() => setOpen(cid)}
                >
                  <Avatar name={name} image={st.channel.image} />
                  <span class="pl-item-t">
                    <span class="pl-item-n">
                      <span>{name}</span>
                      {last && <span class="pl-time">{formatTime(last.created_at, locale)}</span>}
                    </span>
                    <span class="pl-item-p">{lastText}</span>
                  </span>
                  {st.unreadCount > 0 && (
                    <span class="pl-badge" aria-label={t("unread", { n: st.unreadCount })}>
                      {st.unreadCount}
                    </span>
                  )}
                </button>
              </li>
            );
          })}
        </ul>
      </nav>
      <div class="pl-pane">
        {open ? <ChannelView client={client} cid={open} onBack={() => setOpen(undefined)} /> : <p class="pl-note">{t("inbox.pick")}</p>}
      </div>
    </div>
  );
}

export function ConnectionState({ client }: { client: ParleyClient }): JSX.Element | null {
  const t = useT();
  const s = useConnection(client);
  if (s === "open" || s === "idle") return null;
  const key = s === "connecting" ? "state.connecting" : s === "reconnecting" ? "state.reconnecting" : "state.closed";
  return (
    <p class="pl-state" role="status">
      {t(key)}
    </p>
  );
}
