import type { ParleyClient } from "@parley/client";
import type { JSX } from "preact";
import { useEffect, useState } from "preact/hooks";
import { ChannelView, channelName } from "./Channel.tsx";
import { useConnection, useRuntime, useStore, useT } from "./hooks.ts";
import { Avatar, formatTime } from "./text.tsx";

export function Inbox({ client, initial }: { client: ParleyClient; initial?: string }): JSX.Element {
  const t = useT();
  const { locale } = useRuntime();
  const snap = useStore(client);
  const [open, setOpen] = useState<string | undefined>(initial);
  useEffect(() => {
    if (initial) setOpen(initial);
  }, [initial]);
  const myId = snap.me?.id;
  return (
    <div class="pl-inbox" data-open={open ? "true" : "false"}>
      <nav class="pl-list" aria-label={t("inbox.label")}>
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
