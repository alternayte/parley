import { useEffect, useState } from "react";
import {
  appHeaders,
  call,
  decideFlag,
  deleteBlocklist,
  listBans,
  listBlocklists,
  listFlags,
  putBlocklist,
  unbanUser,
  type AppView,
  type Ban,
  type Blocklist,
  type Flag,
} from "../api";
import { t, tf } from "../copy";
import { ErrorText, useAction } from "../ui";

type Status = "open" | "dismissed" | "actioned";
type Action = "dismiss" | "delete_message" | "ban_user" | "freeze_channel";

/** The review queue, blocklists and bans of an app (§14, §15.4). People show at full; reads of policy channels are audited. */
export function ModerationPage({ app }: { app: AppView }) {
  return (
    <section>
      <h1>{t("mod.title")}</h1>
      <p className="sub">{t("mod.intro")}</p>
      <Queue app={app} />
      <Blocklists app={app} />
      <Bans app={app} />
    </section>
  );
}

function who(ref?: { name?: string; id?: string } | null): string {
  if (!ref) return t("mod.system");
  return ref.name ? `${ref.name} (${ref.id})` : (ref.id ?? "");
}

function Queue({ app }: { app: AppView }) {
  const headers = appHeaders(app.api_key);
  const [status, setStatus] = useState<Status>("open");
  const [flags, setFlags] = useState<Flag[] | null>(null);
  const [notice, setNotice] = useState("");

  const load = useAction(async () => {
    setFlags((await call(listFlags({ headers, query: { status } }))).flags ?? []);
  });
  useEffect(() => {
    void load.run();
  }, [app.id, status]);

  const decide = useAction(async (f: Flag, action: Action) => {
    await call(decideFlag({ headers, path: { flag_id: f.id }, body: { action } }));
    setNotice(t(`mod.done.${action}`));
    await load.run();
  });

  return (
    <>
      <h2>{t("mod.queue")}</h2>
      <label>
        {t("mod.status")}
        <select value={status} onChange={(e) => setStatus(e.target.value as Status)}>
          <option value="open">{t("mod.status.open")}</option>
          <option value="actioned">{t("mod.status.actioned")}</option>
          <option value="dismissed">{t("mod.status.dismissed")}</option>
        </select>
      </label>
      {notice && (
        <p className="ok" role="status">
          {notice}
        </p>
      )}
      <ErrorText error={load.error ?? decide.error} />
      {flags === null ? (
        <p>{t("common.loading")}</p>
      ) : flags.length === 0 ? (
        <p className="note">{t(`mod.empty.${status}`)}</p>
      ) : (
        <table className="queue" aria-label={t("mod.queue")}>
          <thead>
            <tr>
              <th>{t("mod.kind")}</th>
              <th>{t("mod.content")}</th>
              <th>{t("mod.reporter")}</th>
              <th>{t("mod.reason")}</th>
              <th>{t("mod.statusCol")}</th>
              <th>
                <span className="sr">{t("channels.actions")}</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {flags.map((f) => (
              <tr key={f.id}>
                <td>
                  {f.kind === "report" ? t("mod.kind.report") : t("mod.kind.flag")}
                  {f.cid && <div className="note">{f.cid}</div>}
                </td>
                <td>
                  {f.message ? (
                    <>
                      <div className="note">{who(f.message.user)}</div>
                      {f.message.type === "deleted" ? <em>{t("mod.deleted")}</em> : <span>{f.message.text ?? t("mod.erased")}</span>}
                    </>
                  ) : (
                    who(f.user)
                  )}
                </td>
                <td>{who(f.reporter)}</td>
                <td>{f.reason || "—"}</td>
                <td>
                  {f.status}
                  {f.decision && <div className="note">{f.decision}</div>}
                </td>
                <td>
                  {f.status === "open" && (
                    <div className="actions">
                      <button type="button" onClick={() => decide.run(f, "dismiss")} disabled={decide.busy}>
                        {t("mod.dismiss")}
                      </button>
                      {f.message && f.message.type !== "deleted" && (
                        <button type="button" onClick={() => decide.run(f, "delete_message")} disabled={decide.busy}>
                          {t("mod.deleteMessage")}
                        </button>
                      )}
                      <button type="button" onClick={() => decide.run(f, "ban_user")} disabled={decide.busy}>
                        {f.cid ? t("mod.banInChannel") : t("mod.banInApp")}
                      </button>
                      {f.cid && (
                        <button type="button" onClick={() => decide.run(f, "freeze_channel")} disabled={decide.busy}>
                          {t("mod.freeze")}
                        </button>
                      )}
                    </div>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

function Blocklists({ app }: { app: AppView }) {
  const headers = appHeaders(app.api_key);
  const [lists, setLists] = useState<Blocklist[] | null>(null);
  const [notice, setNotice] = useState("");

  const load = useAction(async () => {
    setLists((await call(listBlocklists({ headers }))).blocklists ?? []);
  });
  useEffect(() => {
    void load.run();
  }, [app.id]);

  const save = useAction(async (el: HTMLFormElement) => {
    const form = new FormData(el);
    const name = String(form.get("name")).trim();
    const words = String(form.get("words"))
      .split("\n")
      .map((w) => w.trim())
      .filter(Boolean);
    const mode = form.get("mode") === "regex" ? "regex" : "word";
    await call(putBlocklist({ headers, path: { name }, body: { mode, words } }));
    setNotice(tf("mod.blocklistSaved", { name }));
    el.reset();
    await load.run();
  });
  const remove = useAction(async (name: string) => {
    await call(deleteBlocklist({ headers, path: { name } }));
    setNotice(tf("mod.blocklistDeleted", { name }));
    await load.run();
  });

  return (
    <>
      <h2>{t("mod.blocklists")}</h2>
      <p className="note">{t("mod.blocklistsIntro")}</p>
      <ErrorText error={load.error ?? remove.error} />
      {lists && lists.length > 0 && (
        <table aria-label={t("mod.blocklists")}>
          <thead>
            <tr>
              <th>{t("mod.listName")}</th>
              <th>{t("mod.mode")}</th>
              <th>{t("mod.entries")}</th>
              <th>
                <span className="sr">{t("channels.actions")}</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {lists.map((b) => (
              <tr key={b.name}>
                <td>
                  <code>{b.name}</code>
                </td>
                <td>{b.mode}</td>
                <td>{(b.words ?? []).join(", ")}</td>
                <td>
                  <button type="button" onClick={() => remove.run(b.name)} disabled={remove.busy}>
                    {t("mod.deleteList")}
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <form
        className="stack"
        aria-label={t("mod.saveList")}
        onSubmit={(e) => {
          e.preventDefault();
          void save.run(e.currentTarget);
        }}
      >
        <label>
          {t("mod.listName")}
          <input name="name" required pattern="[a-z0-9_\-]{1,64}" />
        </label>
        <label>
          {t("mod.mode")}
          <select name="mode" defaultValue="word">
            <option value="word">{t("mod.mode.word")}</option>
            <option value="regex">{t("mod.mode.regex")}</option>
          </select>
        </label>
        <label>
          {t("mod.words")}
          <textarea name="words" rows={4} />
        </label>
        <button type="submit" disabled={save.busy}>
          {t("mod.saveList")}
        </button>
        {notice && (
          <p className="ok" role="status">
            {notice}
          </p>
        )}
        <ErrorText error={save.error} />
      </form>
    </>
  );
}

function Bans({ app }: { app: AppView }) {
  const headers = appHeaders(app.api_key);
  const [bans, setBans] = useState<Ban[] | null>(null);

  const load = useAction(async () => {
    setBans((await call(listBans({ headers, query: { active: true } }))).bans ?? []);
  });
  useEffect(() => {
    void load.run();
  }, [app.id]);

  const lift = useAction(async (b: Ban) => {
    await call(unbanUser({ headers, query: { user_id: b.user.id, cid: b.cid || undefined } }));
    await load.run();
  });

  return (
    <>
      <h2>{t("mod.bans")}</h2>
      <ErrorText error={load.error ?? lift.error} />
      {bans === null ? (
        <p>{t("common.loading")}</p>
      ) : bans.length === 0 ? (
        <p className="note">{t("mod.noBans")}</p>
      ) : (
        <table aria-label={t("mod.bans")}>
          <thead>
            <tr>
              <th>{t("mod.user")}</th>
              <th>{t("mod.scope")}</th>
              <th>{t("mod.reason")}</th>
              <th>{t("mod.ends")}</th>
              <th>
                <span className="sr">{t("channels.actions")}</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {bans.map((b) => (
              <tr key={`${b.user.id}:${b.cid ?? ""}`}>
                <td>{who(b.user)}</td>
                <td>{b.cid || t("mod.appWide")}</td>
                <td>{b.reason || "—"}</td>
                <td>{b.expires_at ? new Date(b.expires_at).toLocaleString() : t("mod.noEnd")}</td>
                <td>
                  <button type="button" onClick={() => lift.run(b)} disabled={lift.busy}>
                    {t("mod.lift")}
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}
