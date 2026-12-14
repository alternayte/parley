import type { Attachment, ParleyClient, StoredMessage } from "@parley/client";
import type { JSX } from "preact";
import { useEffect, useState } from "preact/hooks";
import { errorText, useRuntime, useT } from "./hooks.ts";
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
  onThread?: (id: string) => void;
}

export function MessageItem({ client, message: m, myId, onThread }: Props): JSX.Element {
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
      <Avatar name={m.user?.name ?? "?"} image={m.user?.image} />
      <div class="pl-m-body">
        <div class="pl-m-who">
          <span>{name}</span>
          <time class="pl-m-meta" dateTime={m.created_at}>
            {formatTime(m.created_at, locale)}
          </time>
          {m.revision > 1 && !deleted && <span class="pl-m-meta">({t("message.edited")})</span>}
          {m.status === "pending" && <span class="pl-m-meta">{t("message.pending")}</span>}
          {m.status === "failed" && <span class="pl-m-meta pl-m-fail">{t("message.failed")}</span>}
        </div>
        {deleted ? (
          <div class="pl-m-deleted">{t("message.deleted")}</div>
        ) : editing ? (
          <EditBox
            text={m.text}
            onCancel={() => setEditing(false)}
            onSave={(text) => {
              setEditing(false);
              act(client.editMessage(m.id, { text }));
            }}
          />
        ) : (
          <>
            {m.text && <MessageText text={m.text} />}
            {(m.attachments ?? []).map((a, i) => (
              <AttachmentView key={i} client={client} a={a} />
            ))}
            {m.preview && <PreviewCard p={m.preview} />}
          </>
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

function PreviewCard({ p }: { p: NonNullable<StoredMessage["preview"]> }) {
  const t = useT();
  return (
    <section class="pl-preview" aria-label={t("message.preview")}>
      {p.site_name && <span class="pl-preview-site">{p.site_name}</span>}
      {p.title && (
        <a class="pl-preview-title" href={p.url} target="_blank" rel="noopener noreferrer nofollow ugc">
          {p.title}
        </a>
      )}
      {p.description && <span class="pl-preview-desc">{p.description}</span>}
      {p.image_url && /^https:\/\//.test(p.image_url) && <img src={p.image_url} alt="" loading="lazy" referrerPolicy="no-referrer" />}
    </section>
  );
}
