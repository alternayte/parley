import { ParleyError, type ChannelPolicy, type Member, type ParleyClient, type UploadView } from "@parley/client";
import type { JSX } from "preact";
import { useRef, useState } from "preact/hooks";
import { errorText, useRuntime, useT } from "./hooks.ts";
import { audienceText } from "./policy.tsx";

interface Pending {
  key: number;
  name: string;
  upload?: UploadView;
  error?: string;
}

interface Props {
  client: ParleyClient;
  cid: string;
  parentId?: string;
  /** The policy block of the channel: it gives the audiences the viewer may pick. */
  policy?: ChannelPolicy;
  /** The members as the viewer sees them, for mentions. */
  members?: Member[];
  myId?: string;
}

/** A draft that the name guard stopped, kept so that the user can send it again or edit it. */
interface Guarded {
  blocked: boolean;
  text: string;
  files: Pending[];
  audience: string;
  mentions: string[];
}

let nextKey = 1;
const mentionQuery = /(^|\s)@([^\s@]{0,40})$/;
const maxSuggestions = 6;

export function Composer({ client, cid, parentId, policy, members = [], myId }: Props): JSX.Element {
  const t = useT();
  const { locale } = useRuntime();
  const [text, setText] = useState("");
  const [files, setFiles] = useState<Pending[]>([]);
  const [error, setError] = useState("");
  const [audience, setAudience] = useState("");
  const [guard, setGuard] = useState<Guarded>();
  const [named, setNamed] = useState<Map<string, string>>(new Map()); // mention text → user ID or handle
  const [query, setQuery] = useState<string>();
  const [active, setActive] = useState(0);
  const input = useRef<HTMLTextAreaElement>(null);
  const picker = useRef<HTMLInputElement>(null);
  const uploading = files.some((f) => !f.upload && !f.error);
  const ready = files.filter((f) => f.upload);
  const canSend = !uploading && (text.trim() !== "" || ready.length > 0);
  // A reply takes the audience of its parent, so only the channel composer offers the picker.
  const audiences = (!parentId ? (policy?.audiences ?? []) : []).filter((a): a is string[] => !!a?.length);

  // Members the viewer may mention: everyone but hidden participants and the viewer (§15.2).
  const candidates = members.filter((m) => m.user.id !== myId && m.user.level !== "hidden");
  const suggestions =
    query === undefined ? [] : candidates.filter((m) => m.user.name.toLowerCase().includes(query.toLowerCase())).slice(0, maxSuggestions);

  const submit = (draft: { text: string; files: Pending[]; audience: string; mentions: string[] }, confirm: boolean) => {
    setError("");
    const ups = draft.files.filter((f) => f.upload);
    const { clientMsgId, done } = client.sendMessage(cid, {
      text: draft.text,
      parent_id: parentId,
      attachments: ups.length ? ups.map((f) => ({ upload_id: f.upload!.id })) : undefined,
      audience: draft.audience ? draft.audience.split(",") : undefined,
      mentions: draft.mentions.length ? draft.mentions : undefined,
      confirm_name_guard: confirm || undefined,
    });
    done.catch((err) => {
      const code = err instanceof ParleyError ? err.code : undefined;
      if (code === "name_guard" || code === "name_guard_blocked") {
        client.store.dropPending(cid, clientMsgId);
        setGuard({ ...draft, blocked: code === "name_guard_blocked" });
        return;
      }
      setError(t("error.generic", { reason: errorText(err) }));
    });
  };

  const send = () => {
    if (!canSend) return;
    const body = text.trim();
    const mentions = [...named].filter(([n]) => body.includes("@" + n)).map(([, id]) => id);
    submit({ text: body, files: ready, audience, mentions }, false);
    client.stopTyping(cid, parentId);
    setText("");
    setFiles([]);
    setNamed(new Map());
    setQuery(undefined);
    input.current?.focus();
  };

  // Puts a stopped draft back into the composer.
  const restore = (g: Guarded) => {
    setText(g.text);
    setFiles(g.files);
    setAudience(g.audience);
    setGuard(undefined);
    input.current?.focus();
  };

  const pick = (m: Member) => {
    const el = input.current;
    const caret = el?.selectionStart ?? text.length;
    const before = text.slice(0, caret).replace(mentionQuery, (_all, lead: string) => `${lead}@${m.user.name} `);
    setText(before + text.slice(caret));
    setNamed((n) => new Map(n).set(m.user.name, m.user.id));
    setQuery(undefined);
    requestAnimationFrame(() => {
      el?.focus();
      el?.setSelectionRange(before.length, before.length);
    });
  };

  const attach = (list: FileList | null) => {
    for (const file of Array.from(list ?? [])) {
      const key = nextKey++;
      setFiles((fs) => [...fs, { key, name: file.name }]);
      client
        .uploadFile(cid, file, file.name)
        .then((upload) => setFiles((fs) => fs.map((f) => (f.key === key ? { ...f, upload } : f))))
        .catch((err) => setFiles((fs) => fs.map((f) => (f.key === key ? { ...f, error: errorText(err) } : f))));
    }
    if (picker.current) picker.current.value = "";
  };

  const listId = `pl-mentions-${cid}-${parentId ?? ""}`;
  return (
    <form
      class="pl-composer"
      onSubmit={(e) => {
        e.preventDefault();
        send();
      }}
    >
      {guard && (
        <div class="pl-guard" role="alertdialog" aria-labelledby={`${listId}-guard`}>
          <p id={`${listId}-guard`}>{guard.blocked ? t("nameGuard.blocked") : t("nameGuard.warn")}</p>
          <div class="pl-edit-row">
            {!guard.blocked && (
              <button
                type="button"
                class="pl-btn"
                onClick={() => {
                  const g = guard;
                  setGuard(undefined);
                  submit(g, true);
                }}
              >
                {t("nameGuard.send")}
              </button>
            )}
            <button type="button" class={guard.blocked ? "pl-btn" : "pl-ghost"} onClick={() => restore(guard)}>
              {t("nameGuard.edit")}
            </button>
          </div>
        </div>
      )}
      {files.length > 0 && (
        <ul class="pl-chips">
          {files.map((f) => (
            <li key={f.key} class="pl-chip">
              <span>
                {f.error
                  ? t("composer.uploadFailed", { name: f.name, reason: f.error })
                  : f.upload
                    ? f.name
                    : t("composer.uploading", { name: f.name })}
              </span>
              <button
                type="button"
                aria-label={t("composer.remove", { name: f.name })}
                onClick={() => setFiles((fs) => fs.filter((x) => x.key !== f.key))}
              >
                ×
              </button>
            </li>
          ))}
        </ul>
      )}
      {audiences.length > 0 && (
        <label class="pl-aud">
          <span>{t("composer.audience")}</span>
          <select value={audience} onChange={(e) => setAudience(e.currentTarget.value)}>
            <option value="">{t("composer.audience.all")}</option>
            {audiences.map((a) => (
              <option key={a.join(",")} value={a.join(",")}>
                {t("composer.audience.only", { parties: audienceText(policy, locale, a) })}
              </option>
            ))}
          </select>
        </label>
      )}
      {suggestions.length > 0 && (
        <ul class="pl-mentions" id={listId} role="listbox" aria-label={t("composer.mentions")}>
          {suggestions.map((m, i) => (
            <li
              key={m.user.id}
              id={`${listId}-${i}`}
              role="option"
              aria-selected={i === active}
              onMouseDown={(e) => {
                e.preventDefault();
                pick(m);
              }}
            >
              {m.user.name}
            </li>
          ))}
        </ul>
      )}
      <div class="pl-composer-row">
        <button
          type="button"
          class="pl-ghost"
          aria-label={t("composer.attach")}
          title={t("composer.attach")}
          onClick={() => picker.current?.click()}
        >
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
            <path d="M21 11.5l-8.6 8.6a5 5 0 01-7.1-7.1l8.6-8.6a3.5 3.5 0 015 5L10.3 18a2 2 0 01-2.8-2.8l7.9-7.9" />
          </svg>
        </button>
        <input ref={picker} type="file" multiple hidden onChange={(e) => attach(e.currentTarget.files)} />
        <textarea
          ref={input}
          class="pl-input"
          rows={1}
          aria-label={t("composer.label")}
          placeholder={t("composer.placeholder")}
          maxLength={20000}
          value={text}
          aria-autocomplete="list"
          aria-controls={suggestions.length > 0 ? listId : undefined}
          aria-activedescendant={suggestions.length > 0 ? `${listId}-${active}` : undefined}
          onInput={(e) => {
            const el = e.currentTarget;
            const v = el.value;
            setText(v);
            const q = mentionQuery.exec(v.slice(0, el.selectionStart ?? v.length));
            setQuery(q ? q[2] : undefined);
            setActive(0);
            if (v) client.startTyping(cid, parentId);
            else client.stopTyping(cid, parentId);
            el.style.height = "auto";
            el.style.height = `${el.scrollHeight}px`;
          }}
          onKeyDown={(e) => {
            if (suggestions.length > 0) {
              if (e.key === "ArrowDown" || e.key === "ArrowUp") {
                e.preventDefault();
                const n = suggestions.length;
                setActive((a) => (a + (e.key === "ArrowDown" ? 1 : n - 1)) % n);
                return;
              }
              if (e.key === "Enter" || e.key === "Tab") {
                e.preventDefault();
                pick(suggestions[active] ?? suggestions[0]!);
                return;
              }
              if (e.key === "Escape") {
                e.preventDefault();
                setQuery(undefined);
                return;
              }
            }
            if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
              e.preventDefault();
              send();
            }
          }}
        />
        <button type="submit" class="pl-btn" disabled={!canSend}>
          {t("composer.send")}
        </button>
      </div>
      {error && (
        <div class="pl-alert" role="alert">
          {error}
        </div>
      )}
    </form>
  );
}
