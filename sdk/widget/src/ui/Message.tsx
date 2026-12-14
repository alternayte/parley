import type { Attachment, ChannelPolicy, ParleyClient, StoredMessage } from "@parley/client";
import type { ComponentChildren, JSX } from "preact";
import { useEffect, useState } from "preact/hooks";
import { errorText, useRuntime, useT } from "./hooks.ts";
import { PartyTag, audienceText } from "./policy.tsx";
import { Avatar, MessageText, formatSize, formatTime } from "./text.tsx";

/** Reaction types the picker offers, with the emoji that shows them. */
export const reactionEmoji: Record<string, string> = {
  like: "👍",
  love: "❤️",
  haha: "😂",
  tada: "🎉",
  wow: "😮",
  sad: "😢",
};

interface Props {
  client: ParleyClient;
  message: StoredMessage;
  myId?: string;
  /** The policy block of the channel, in a policy channel. */
  policy?: ChannelPolicy;
  onThread?: (id: string) => void;
}

export function MessageItem({ client, message: m, myId, policy, onThread }: Props): JSX.Element {
  const t = useT();
  const { locale } = useRuntime();
  const [editing, setEditing] = useState(false);
  const [picking, setPicking] = useState(false);
  const [error, setError] = useState("");
  const mine = !!myId && m.user?.id === myId;
  const name = mine ? t("message.you") : (m.user?.name ?? "");
  const deleted = m.type === "deleted" || !!m.deleted_at;

  const act = (p: Promise<unknown>) => {
    setError("");
    p.catch((err) => setError(t("error.generic", { reason: errorText(err) })));
  };
  const toggle = (type: string) =>
    act(m.own_reactions?.includes(type) ? client.removeReaction(m.id, type) : client.addReaction(m.id, type));

  return (
    <li class="pl-m" data-message-id={m.id}>
      <Avatar name={m.user?.name ?? "?"} image={m.user?.image} level={mine ? undefined : m.user?.level} remote={!policy} />
      <div class="pl-m-body">
        <div class="pl-m-who">
          <span class={!mine && m.user?.level === "alias" ? "pl-aliasname" : undefined}>{name}</span>
          {policy && <PartyTag policy={policy} party={mine ? policy.party : m.user?.party} level={mine ? undefined : m.user?.level} />}
          <time class="pl-m-meta" dateTime={m.created_at}>
            {formatTime(m.created_at, locale)}
          </time>
          {m.revision > 1 && !deleted && <span class="pl-m-meta">({t("message.edited")})</span>}
          {m.status === "pending" && <span class="pl-m-meta">{t("message.pending")}</span>}
          {m.status === "failed" && <span class="pl-m-meta pl-m-fail">{t("message.failed")}</span>}
        </div>
        {deleted ? (
          <div class="pl-m-deleted">{t("message.deleted")}</div>
        ) : m.erased ? (
          <div class="pl-m-deleted">{t("message.erased")}</div>
        ) : editing ? (
          <EditBox
            text={m.text ?? ""}
            onCancel={() => setEditing(false)}
            onSave={(text) => {
              setEditing(false);
              act(client.editMessage(m.id, { text }));
            }}
          />
        ) : (
          <Restricted policy={policy} audience={m.audience ?? undefined}>
            {m.text && <MessageText text={m.text} />}
            {(m.attachments ?? []).map((a, i) => (
              <AttachmentView key={i} client={client} a={a} />
            ))}
            {m.preview && <PreviewCard client={client} p={m.preview} policy={!!policy} />}
          </Restricted>
        )}
        {!deleted && Object.keys(m.reaction_counts ?? {}).length > 0 && (
          <div class="pl-reacts">
            {Object.entries(m.reaction_counts).map(([type, n]) => (
              <button
                key={type}
                type="button"
                class="pl-react"
                aria-pressed={m.own_reactions?.includes(type) ? "true" : "false"}
                aria-label={t("message.reaction", { type: reactionEmoji[type] ?? type, n })}
                onClick={() => toggle(type)}
              >
                {reactionEmoji[type] ?? type} {n}
              </button>
            ))}
          </div>
        )}
        {onThread && !deleted && m.reply_count > 0 && (
          <button type="button" class="pl-replies" onClick={() => onThread(m.id)}>
            {m.reply_count === 1 ? t("message.replies.one") : t("message.replies.other", { n: m.reply_count })}
          </button>
        )}
        {!deleted && m.status === "sent" && !editing && (
          <div class="pl-m-tools" role="group" aria-label={name}>
            <button type="button" aria-expanded={picking} onClick={() => setPicking(!picking)}>
              {t("message.react")}
            </button>
            {onThread && (
              <button type="button" onClick={() => onThread(m.id)}>
                {t("message.reply")}
              </button>
            )}
            {mine && (
              <button type="button" onClick={() => setEditing(true)}>
                {t("message.edit")}
              </button>
            )}
            {mine && (
              <button type="button" onClick={() => window.confirm(t("message.confirmDelete")) && act(client.deleteMessage(m.id))}>
                {t("message.delete")}
              </button>
            )}
          </div>
        )}
        {picking && (
          <div class="pl-picker" role="group" aria-label={t("message.react")}>
            {Object.entries(reactionEmoji).map(([type, emoji]) => (
              <button
                key={type}
                type="button"
                aria-label={type}
                onClick={() => {
                  setPicking(false);
                  toggle(type);
                }}
              >
                {emoji}
              </button>
            ))}
          </div>
        )}
        {error && (
          <div class="pl-alert" role="alert">
            {error}
          </div>
        )}
      </div>
    </li>
  );
}

function EditBox({ text, onSave, onCancel }: { text: string; onSave: (t: string) => void; onCancel: () => void }) {
  const t = useT();
  const [v, setV] = useState(text);
  return (
    <form
      class="pl-edit"
      onSubmit={(e) => {
        e.preventDefault();
        if (v.trim()) onSave(v);
      }}
    >
      <textarea
        class="pl-input"
        aria-label={t("message.edit")}
        value={v}
        rows={2}
        onInput={(e) => setV(e.currentTarget.value)}
        onKeyDown={(e) => e.key === "Escape" && onCancel()}
      />
      <div class="pl-edit-row">
        <button type="submit" class="pl-btn">
          {t("message.save")}
        </button>
        <button type="button" class="pl-ghost" onClick={onCancel}>
          {t("message.cancel")}
        </button>
      </div>
    </form>
  );
}

function AttachmentView({ client, a }: { client: ParleyClient; a: Attachment }) {
  const t = useT();
  const { locale } = useRuntime();
  const [thumb, setThumb] = useState<string>();
  const isImage = a.type === "file" && !!a.upload_id && /^image\/(png|jpeg|gif|webp)$/.test(a.mime ?? "");
  useEffect(() => {
    if (!isImage || !a.upload_id) return;
    let url = "";
    let live = true;
    client
      .downloadFile(a.upload_id)
      .then((b) => {
        url = URL.createObjectURL(b);
        if (live) setThumb(url);
      })
      .catch(() => undefined);
    return () => {
      live = false;
      if (url) URL.revokeObjectURL(url);
    };
  }, [a.upload_id, isImage]);

  if (a.type === "url") {
    return (
      <div>
        <MessageText text={a.url} />
      </div>
    );
  }
  const name = a.name || "file";
  const download = async () => {
    const blob = await client.downloadFile(a.upload_id!);
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = name;
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 10_000);
  };
  return (
    <div>
      {thumb && <img class="pl-thumb" src={thumb} alt={name} />}
      <button type="button" class="pl-file" aria-label={t("message.download", { name })} onClick={() => void download()}>
        <span>{name}</span>
        {a.size !== undefined && <span class="pl-m-meta">{formatSize(a.size, locale)}</span>}
      </button>
    </div>
  );
}

/** A message with a restricted audience sits in an amber margin bar that names the parties who see it. */
function Restricted({ policy, audience, children }: { policy?: ChannelPolicy; audience?: string[]; children: ComponentChildren }) {
  const t = useT();
  const { locale } = useRuntime();
  if (!audience?.length) return <>{children}</>;
  return (
    <div class="pl-restricted">
      <div class="pl-restricted-label">
        <svg width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" aria-hidden="true">
          <rect x="3" y="7" width="10" height="7" rx="1.5" />
          <path d="M5.5 7V5a2.5 2.5 0 0 1 5 0v2" />
        </svg>
        {t("message.restricted", { parties: audienceText(policy, locale, audience) })}
      </div>
      {children}
    </div>
  );
}

/**
 * A link preview. In a policy channel the image comes only from Parley's media proxy, never from a third party
 * (§9.6, §11.3); elsewhere it may be any https image.
 */
function PreviewCard({ client, p, policy }: { client: ParleyClient; p: NonNullable<StoredMessage["preview"]>; policy: boolean }) {
  const t = useT();
  const img = p.image_url
    ? policy
      ? p.image_url.startsWith("/v1/media/")
        ? client.resolveUrl(p.image_url)
        : ""
      : /^https:\/\//.test(p.image_url)
        ? p.image_url
        : ""
    : "";
  return (
    <section class="pl-preview" aria-label={t("message.preview")}>
      {p.site_name && <span class="pl-preview-site">{p.site_name}</span>}
      {p.title && (
        <a class="pl-preview-title" href={p.url} target="_blank" rel="noopener noreferrer nofollow ugc">
          {p.title}
        </a>
      )}
      {p.description && <span class="pl-preview-desc">{p.description}</span>}
      {img && <img src={img} alt="" loading="lazy" referrerPolicy="no-referrer" />}
    </section>
  );
}
