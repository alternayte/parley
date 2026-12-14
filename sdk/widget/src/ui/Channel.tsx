import type { ChannelState, ParleyClient, StoredMessage } from "@parley/client";
import type { JSX } from "preact";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { Composer } from "./Composer.tsx";
import { errorText, useStore, useT, type T } from "./hooks.ts";
import { MessageItem } from "./Message.tsx";
import { PolicyBanner } from "./policy.tsx";

/** At most this many messages stay in the DOM; older ones load again on demand. */
const domLimit = 300;
const pageSize = 50;

/** The display name of a channel: its name, or the other members of a 1:1 or small group. */
export function channelName(st: ChannelState | undefined, myId: string | undefined): string {
  if (!st) return "";
  if (st.channel.name) return st.channel.name;
  const others = st.members.filter((m) => m.user.id !== myId).map((m) => m.user.name);
  return others.length ? others.join(", ") : st.channel.id;
}

function typingText(t: T, st: ChannelState, myId: string | undefined, parentId: string): string {
  const names = [...st.typing.values()].filter((x) => x.parentId === parentId && x.user.id !== myId).map((x) => x.user.name);
  if (names.length === 0) return "";
  if (names.length === 1) return t("typing.one", { name: names[0]! });
  if (names.length === 2) return t("typing.two", { a: names[0]!, b: names[1]! });
  return t("typing.many");
}

export function ChannelView({ client, cid, onBack }: { client: ParleyClient; cid: string; onBack?: () => void }): JSX.Element {
  const t = useT();
  const snap = useStore(client);
  const st = snap.channels.get(cid);
  const myId = snap.me?.id;
  const [thread, setThread] = useState<string>();
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [more, setMore] = useState(true);
  const [limit, setLimit] = useState(domLimit);

  useEffect(() => {
    let live = true;
    setLoading(true);
    setThread(undefined);
    setError("");
    setLimit(domLimit);
    (async () => {
      if (!client.store.channel(cid)) await client.getChannel(cid);
      const items = await client.loadHistory(cid, { limit: pageSize });
      if (live) setMore(items.length === pageSize);
    })()
      .catch((err) => live && setError(errorText(err)))
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, [client, cid]);

  const top = (st?.messages ?? []).filter((m) => !m.parent_id || m.show_in_channel);
  const shown = top.slice(-limit);
  const lastSeq = st?.lastSeq ?? 0;
  const unread = st?.unreadCount ?? 0;

  // Mark the channel read while the user can see it.
  useEffect(() => {
    if (!st || loading || unread === 0) return;
    const mark = () => document.visibilityState === "visible" && client.markRead(cid).catch(() => undefined);
    mark();
    document.addEventListener("visibilitychange", mark);
    return () => document.removeEventListener("visibilitychange", mark);
  }, [cid, lastSeq, loading, unread]);

  const log = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  const lastId = shown[shown.length - 1]?.id;
  useLayoutEffect(() => {
    const el = log.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [lastId, loading]);

  const older = async () => {
    const first = top.find((m) => m.seq > 0);
    if (top.length > shown.length) {
      setLimit((l) => l + pageSize);
      return;
    }
    if (!first) return;
    try {
      const items = await client.loadHistory(cid, { before: first.seq, limit: pageSize });
      setMore(items.length === pageSize);
      setLimit((l) => l + pageSize);
    } catch (err) {
      setError(errorText(err));
    }
  };

  if (!st && !loading) {
    return (
      <div class="pl-note" role="alert">
        {error ? t("error.generic", { reason: error }) : t("channel.notFound")}
      </div>
    );
  }
  const name = channelName(st, myId);
  return (
    <div class="pl-chat" data-thread={thread ? "true" : "false"}>
      <section class="pl-main" aria-label={name}>
        <header class="pl-head">
          {onBack && (
            <button type="button" class="pl-ghost pl-back" onClick={onBack}>
              ← <span class="pl-sr">{t("inbox.back")}</span>
            </button>
          )}
          <h2>{name}</h2>
          {st && <span class="pl-sub">{t("channel.members", { n: st.channel.member_count })}</span>}
        </header>
        {st?.channel.policy && <PolicyBanner client={client} st={st} />}
        <div
          ref={log}
          class="pl-log"
          role="log"
          aria-live="polite"
          aria-busy={loading}
          onScroll={(e) => {
            const el = e.currentTarget;
            stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
          }}
        >
          <ol class="pl-msgs">
            {(more || top.length > shown.length) && !loading && (
              <li>
                <button type="button" class="pl-older" onClick={() => void older()}>
                  {t("channel.older")}
                </button>
              </li>
            )}
            {loading && <li class="pl-note">{t("channel.loading")}</li>}
            {!loading && shown.length === 0 && <li class="pl-note">{t("channel.empty")}</li>}
            {shown.map((m) => (
              <MessageItem
                key={m.client_msg_id ?? m.id}
                client={client}
                message={m}
                myId={myId}
                policy={st?.channel.policy}
                onThread={setThread}
              />
            ))}
          </ol>
        </div>
        {error && (
          <div class="pl-alert" role="alert">
            {t("error.generic", { reason: error })}
          </div>
        )}
        <div class="pl-typing" aria-live="polite">
          {st ? typingText(t, st, myId, "") : ""}
        </div>
        <Composer client={client} cid={cid} policy={st?.channel.policy} members={st?.members} myId={myId} />
      </section>
      {thread && st && <Thread client={client} st={st} parentId={thread} myId={myId} onClose={() => setThread(undefined)} />}
    </div>
  );
}

function Thread(props: { client: ParleyClient; st: ChannelState; parentId: string; myId?: string; onClose: () => void }): JSX.Element {
  const { client, st, parentId, myId, onClose } = props;
  const t = useT();
  const [error, setError] = useState("");
  useEffect(() => {
    client.loadReplies(parentId, { limit: 100 }).catch((err) => setError(errorText(err)));
  }, [client, parentId]);
  const parent = st.messages.find((m) => m.id === parentId);
  const replies: StoredMessage[] = st.messages.filter((m) => m.parent_id === parentId);
  return (
    <section class="pl-thread" aria-label={t("thread.title")} onKeyDown={(e) => e.key === "Escape" && onClose()}>
      <header class="pl-head">
        <h2>{t("thread.title")}</h2>
        <button type="button" class="pl-ghost" aria-label={t("thread.close")} onClick={onClose}>
          ×
        </button>
      </header>
      <div class="pl-log" role="log" aria-live="polite">
        <ol class="pl-msgs">
          {parent && <MessageItem client={client} message={parent} myId={myId} policy={st.channel.policy} />}
          {replies.map((m) => (
            <MessageItem key={m.client_msg_id ?? m.id} client={client} message={m} myId={myId} policy={st.channel.policy} />
          ))}
        </ol>
      </div>
      {error && (
        <div class="pl-alert" role="alert">
          {t("error.generic", { reason: error })}
        </div>
      )}
      <div class="pl-typing" aria-live="polite">
        {typingText(t, st, myId, parentId)}
      </div>
      <Composer client={client} cid={st.cid} parentId={parentId} policy={st.channel.policy} members={st.members} myId={myId} />
    </section>
  );
}
