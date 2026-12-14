import type { ParleyClient, UploadView } from "@parley/client";
import type { JSX } from "preact";
import { useRef, useState } from "preact/hooks";
import { errorText, useT } from "./hooks.ts";

interface Pending {
  key: number;
  name: string;
  upload?: UploadView;
  error?: string;
}

let nextKey = 1;

export function Composer({ client, cid, parentId }: { client: ParleyClient; cid: string; parentId?: string }): JSX.Element {
  const t = useT();
  const [text, setText] = useState("");
  const [files, setFiles] = useState<Pending[]>([]);
  const [error, setError] = useState("");
  const input = useRef<HTMLTextAreaElement>(null);
  const picker = useRef<HTMLInputElement>(null);
  const uploading = files.some((f) => !f.upload && !f.error);
  const ready = files.filter((f) => f.upload);
  const canSend = !uploading && (text.trim() !== "" || ready.length > 0);

  const send = () => {
    if (!canSend) return;
    setError("");
    const { done } = client.sendMessage(cid, {
      text: text.trim(),
      parent_id: parentId,
      attachments: ready.length ? ready.map((f) => ({ upload_id: f.upload!.id })) : undefined,
    });
    done.catch((err) => setError(t("error.generic", { reason: errorText(err) })));
    client.stopTyping(cid, parentId);
    setText("");
    setFiles([]);
    input.current?.focus();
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

  return (
    <form
      class="pl-composer"
      onSubmit={(e) => {
        e.preventDefault();
        send();
      }}
    >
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
          onInput={(e) => {
            const v = e.currentTarget.value;
            setText(v);
            if (v) client.startTyping(cid, parentId);
            else client.stopTyping(cid, parentId);
            e.currentTarget.style.height = "auto";
            e.currentTarget.style.height = `${e.currentTarget.scrollHeight}px`;
          }}
          onKeyDown={(e) => {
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
