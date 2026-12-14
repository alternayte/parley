import { useEffect, useState } from "react";
import {
  call,
  createAccessToken,
  listAccessTokens,
  listApps,
  revokeAccessToken,
  type AccessTokenView,
  type AccountOutBody,
  type AppView,
  type CreatedTokenOutBody,
} from "../api";
import { t } from "../copy";
import { CopyValue, ErrorText, useAction } from "../ui";

const scopes = ["read", "write", "admin", "records", "audit"] as const;

/** Access tokens for the CLI, CI and agents (§15.5): instance or app scope, scopes, expiry and revocation. */
export function TokensPage({ account }: { account: AccountOutBody }) {
  const [tokens, setTokens] = useState<AccessTokenView[] | null>(null);
  const [apps, setApps] = useState<AppView[]>([]);
  const [created, setCreated] = useState<CreatedTokenOutBody | null>(null);
  const load = useAction(async () => {
    setTokens((await call(listAccessTokens())).tokens ?? []);
    setApps((await call(listApps())).apps ?? []);
  });
  useEffect(() => {
    void load.run();
  }, []);
  const appName = (id?: string) => (id ? (apps.find((a) => a.id === id)?.name ?? id) : t("tokens.instance"));

  const create = useAction(async (el: HTMLFormElement) => {
    const form = new FormData(el);
    const appID = String(form.get("app_id"));
    const days = Number(form.get("expires_in_days"));
    setCreated(
      await call(
        createAccessToken({
          body: {
            name: String(form.get("name")).trim(),
            kind: String(form.get("kind")) as "person" | "agent" | "ci",
            scopes: scopes.filter((s) => form.get("scope." + s) === "on"),
            app_id: appID || undefined,
            expires_in_days: days > 0 ? days : undefined,
          },
        }),
      ),
    );
    el.reset();
    await load.run();
  });
  const revoke = useAction(async (id: string) => {
    await call(revokeAccessToken({ path: { token_id: id } }));
    await load.run();
  });

  return (
    <section>
      <h1>{t("tokens.title")}</h1>
      <p className="sub">{t("tokens.intro")}</p>
      <ErrorText error={load.error ?? revoke.error} />
      {tokens === null ? (
        <p>{t("common.loading")}</p>
      ) : tokens.length === 0 ? (
        <p className="note">{t("tokens.empty")}</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>{t("tokens.name")}</th>
              <th>{t("tokens.scope")}</th>
              <th>{t("tokens.scopes")}</th>
              <th>{t("tokens.expires")}</th>
              <th>{t("tokens.lastUsed")}</th>
              <th>
                <span className="sr">{t("channels.actions")}</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {tokens.map((k) => (
              <tr key={k.id}>
                <td>
                  {k.name} <span className="note">({k.kind})</span>
                  <div className="note">
                    <code>{k.prefix}…</code> {k.created_by}
                  </div>
                </td>
                <td>{appName(k.app_id)}</td>
                <td>{(k.scopes ?? []).join(", ")}</td>
                <td>{new Date(k.expires_at).toLocaleDateString()}</td>
                <td>{k.last_used_at ? new Date(k.last_used_at).toLocaleString() : t("tokens.never")}</td>
                <td>
                  {k.revoked_at ? (
                    <span className="note">{t("tokens.revoked")}</span>
                  ) : (
                    <button type="button" onClick={() => revoke.run(k.id)} disabled={revoke.busy}>
                      {t("tokens.revoke")}
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}

      <h2>{t("tokens.create")}</h2>
      {created && (
        <div className="notice">
          <p>{t("tokens.created")}</p>
          <CopyValue label={t("tokens.secret")} value={created.secret} />
          <p className="note">
            <code>parley login {window.location.origin} --token -</code>
          </p>
        </div>
      )}
      <form onSubmit={(e) => (e.preventDefault(), create.run(e.currentTarget))}>
        <div className="fields">
          <label>
            {t("tokens.name")}
            <input name="name" required maxLength={100} placeholder="ci-deploy" />
          </label>
          <label>
            {t("tokens.kind")}
            <select name="kind" defaultValue="ci">
              <option value="person">{t("tokens.kind.person")}</option>
              <option value="agent">{t("tokens.kind.agent")}</option>
              <option value="ci">{t("tokens.kind.ci")}</option>
            </select>
          </label>
          <label>
            {t("tokens.scope")}
            <select name="app_id" defaultValue={account.instance_admin ? "" : (apps[0]?.id ?? "")}>
              {account.instance_admin && <option value="">{t("tokens.instance")}</option>}
              {apps.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name}
                </option>
              ))}
            </select>
          </label>
          <label>
            {t("tokens.expiresIn")}
            <input name="expires_in_days" type="number" min={1} max={365} defaultValue={90} />
          </label>
        </div>
        <fieldset>
          <legend>{t("tokens.scopes")}</legend>
          {scopes.map((s) => (
            <label key={s} className="check">
              <input type="checkbox" name={"scope." + s} defaultChecked={s === "read"} /> {s}
            </label>
          ))}
          <p className="note">{t("tokens.scopesNote")}</p>
        </fieldset>
        <button type="submit" disabled={create.busy}>
          {t("tokens.create")}
        </button>
        <ErrorText error={create.error} />
      </form>
    </section>
  );
}
