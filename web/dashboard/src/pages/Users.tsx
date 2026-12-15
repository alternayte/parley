import { useEffect, useState } from "react";
import {
  appHeaders,
  banUser,
  call,
  deactivateUser,
  listBans,
  listUsers,
  reactivateUser,
  unbanUser,
  type AppView,
  type UserViewDoc as UserView,
} from "../api";
import { t, tf } from "../copy";
import { ErrorText, useAction } from "../ui";

/** The users of an app with app-wide bans and deactivation (§15.4). Users show at full. */
export function UsersPage({ app, admin }: { app: AppView; admin: boolean }) {
  const headers = appHeaders(app.api_key);
  const [query, setQuery] = useState("");
  const [users, setUsers] = useState<UserView[] | null>(null);
  const [next, setNext] = useState<string | undefined>();
  const [banned, setBanned] = useState<Set<string>>(new Set());
  const [notice, setNotice] = useState("");

  const load = useAction(async (after?: string) => {
    const page = await call(listUsers({ headers, query: { q: query || undefined, after } }));
    setUsers((cur) => (after ? [...(cur ?? []), ...(page.users ?? [])] : (page.users ?? [])));
    setNext(page.next || undefined);
    const bans = (await call(listBans({ headers, query: { active: true } }))).bans ?? [];
    setBanned(new Set(bans.filter((b) => !b.cid).map((b) => b.user.id)));
  });
  useEffect(() => {
    void load.run();
  }, [app.id]);

  const ban = useAction(async (u: UserView, hours: number) => {
    await call(banUser({ headers, body: { user_id: u.id, reason: "dashboard", expires_in_s: hours > 0 ? hours * 3600 : undefined } }));
    setNotice(tf("users.banned", { id: u.id }));
    await load.run();
  });
  const unban = useAction(async (u: UserView) => {
    await call(unbanUser({ headers, query: { user_id: u.id } }));
    setNotice(tf("users.unbanned", { id: u.id }));
    await load.run();
  });
  const setActive = useAction(async (u: UserView, active: boolean) => {
    const path = { user_id: u.id };
    await call(active ? reactivateUser({ headers, path }) : deactivateUser({ headers, path }));
    await load.run();
  });

  return (
    <section>
      <h1>{t("users.title")}</h1>
      <p className="sub">{t("users.intro")}</p>
      <form
        className="row"
        role="search"
        onSubmit={(e) => {
          e.preventDefault();
          void load.run();
        }}
      >
        <label>
          {t("users.search")}
          <input value={query} onChange={(e) => setQuery(e.target.value)} />
        </label>
        <button type="submit" disabled={load.busy}>
          {t("users.find")}
        </button>
      </form>
      {notice && (
        <p className="ok" role="status">
          {notice}
        </p>
      )}
      <ErrorText error={load.error ?? ban.error ?? unban.error ?? setActive.error} />
      {users === null ? (
        <p>{t("common.loading")}</p>
      ) : users.length === 0 ? (
        <p className="note">{t("users.empty")}</p>
      ) : (
        <table aria-label={t("users.title")}>
          <thead>
            <tr>
              <th>{t("users.id")}</th>
              <th>{t("users.name")}</th>
              <th>{t("users.state")}</th>
              <th>
                <span className="sr">{t("channels.actions")}</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {users.map((u) => (
              <tr key={u.id}>
                <td>
                  <code>{u.id}</code>
                </td>
                <td>{u.name}</td>
                <td>
                  {u.deactivated_at ? t("users.deactivated") : t("users.active")}
                  {banned.has(u.id) && <div className="error">{t("users.bannedState")}</div>}
                </td>
                <td>
                  <div className="actions">
                    {banned.has(u.id) ? (
                      <button type="button" onClick={() => unban.run(u)} disabled={unban.busy}>
                        {t("users.unban")}
                      </button>
                    ) : (
                      <>
                        <button type="button" onClick={() => ban.run(u, 24)} disabled={ban.busy}>
                          {t("users.ban24")}
                        </button>
                        <button type="button" onClick={() => ban.run(u, 0)} disabled={ban.busy}>
                          {t("users.banForever")}
                        </button>
                      </>
                    )}
                    {admin &&
                      (u.deactivated_at ? (
                        <button type="button" onClick={() => setActive.run(u, true)} disabled={setActive.busy}>
                          {t("users.reactivate")}
                        </button>
                      ) : (
                        <button type="button" onClick={() => setActive.run(u, false)} disabled={setActive.busy}>
                          {t("users.deactivate")}
                        </button>
                      ))}
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {next && (
        <button type="button" onClick={() => load.run(next)} disabled={load.busy}>
          {t("users.more")}
        </button>
      )}
    </section>
  );
}
