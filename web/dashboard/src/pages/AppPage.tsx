import { useEffect, useState } from "react";
import {
  addAppSecret,
  call,
  createDevUserToken,
  getApp,
  listAppSecrets,
  listAppSettingsHistory,
  revokeAppSecret,
  revokeAppTokens,
  updateApp,
  updateAppSettings,
  type AccountOutBody,
  type AddSecretOutBody,
  type AppView,
  type SecretView,
  type SettingChangeView,
  type TokenOutBody,
} from "../api";
import { t } from "../copy";
import { CopyValue, ErrorText, Link, useAction } from "../ui";
import { ChannelsPage } from "./Channels";
import { HooksPage } from "./Hooks";
import { PoliciesPage } from "./Policies";
import { PolicyEditorPage } from "./PolicyEditor";
import { WebhooksPage } from "./Webhooks";

export function AppPage({ id, account, section, sub }: { id: string; account: AccountOutBody; section?: string; sub?: string }) {
  const [app, setApp] = useState<AppView | null>(null);
  const [secrets, setSecrets] = useState<SecretView[]>([]);
  const [history, setHistory] = useState<SettingChangeView[]>([]);
  const [newSecret, setNewSecret] = useState<AddSecretOutBody | null>(null);
  const [token, setToken] = useState<TokenOutBody | null>(null);
  const [notice, setNotice] = useState("");
  const path = { app_id: id };

  const load = useAction(async () => {
    const a = await call(getApp({ path }));
    setApp(a);
    setHistory((await call(listAppSettingsHistory({ path }))).changes ?? []);
    if (a.role === "app_admin") setSecrets((await call(listAppSecrets({ path }))).secrets ?? []);
  });
  useEffect(() => {
    void load.run();
  }, [id]);

  const addSecret = useAction(async () => {
    setNewSecret(await call(addAppSecret({ path })));
    setSecrets((await call(listAppSecrets({ path }))).secrets ?? []);
  });
  const revokeSecret = useAction(async (secretID: string) => {
    await call(revokeAppSecret({ path: { ...path, secret_id: secretID } }));
    setSecrets((await call(listAppSecrets({ path }))).secrets ?? []);
  });
  const saveSettings = useAction(async (form: FormData) => {
    const origins = String(form.get("origins"))
      .split(/\s+/)
      .map((s) => s.trim().replace(/\/+$/, ""))
      .filter(Boolean);
    const a = await call(
      updateAppSettings({
        path,
        body: {
          allowed_origins: origins,
          require_token_expiry: form.get("require_expiry") === "on",
          max_user_token_ttl_s: Number(form.get("max_ttl")),
          client_channel_creation: String(form.get("client_creation")),
        },
      }),
    );
    setApp(a);
    setHistory((await call(listAppSettingsHistory({ path }))).changes ?? []);
    setNotice(t("app.saved"));
  });
  const makeToken = useAction(async (form: FormData) => {
    setToken(await call(createDevUserToken({ path, body: { user_id: String(form.get("user_id")).trim() } })));
  });
  const revokeTokens = useAction(async () => {
    await call(revokeAppTokens({ path }));
    setNotice(t("app.revokeTokensDone"));
  });
  const setStatus = useAction(async (status: "active" | "suspended") => {
    setApp(await call(updateApp({ path, body: { status } })));
  });

  if (!app) return load.error ? <ErrorText error={load.error} /> : <p>{t("common.loading")}</p>;
  const admin = app.role === "app_admin";
  const s = app.settings;
  const overview = (
    <section>
      <h1>{app.name}</h1>
      <dl className="facts">
        <dt>{t("app.status")}</dt>
        <dd>{app.status}</dd>
        <dt>{t("app.role")}</dt>
        <dd>{app.role}</dd>
      </dl>
      <CopyValue label={t("app.apiKey")} value={app.api_key} />
      {notice && (
        <p className="notice" role="status">
          {notice}
        </p>
      )}
      {account.instance_admin && (
        <p>
          {app.status === "active" ? (
            <button type="button" onClick={() => setStatus.run("suspended")} disabled={setStatus.busy}>
              {t("app.suspend")}
            </button>
          ) : (
            <button type="button" onClick={() => setStatus.run("active")} disabled={setStatus.busy}>
              {t("app.reactivate")}
            </button>
          )}
          <ErrorText error={setStatus.error} />
        </p>
      )}

      {admin && (
        <>
          <h2>{t("app.secrets")}</h2>
          <p className="note">{t("app.secretsNote")}</p>
          {newSecret && (
            <div className="notice">
              <p>{t("app.newSecret")}</p>
              <CopyValue label={t("app.secret")} value={newSecret.value} />
            </div>
          )}
          <ul className="plain">
            {secrets.map((x) => (
              <li key={x.id}>
                <code>…{x.last4}</code> {x.revoked_at ? t("app.revoked") : t("app.active")}{" "}
                {!x.revoked_at && (
                  <button type="button" onClick={() => revokeSecret.run(x.id)} disabled={revokeSecret.busy}>
                    {t("app.revoke")}
                  </button>
                )}
              </li>
            ))}
          </ul>
          <button type="button" onClick={() => addSecret.run()} disabled={addSecret.busy}>
            {t("app.addSecret")}
          </button>
          <ErrorText error={addSecret.error ?? revokeSecret.error} />

          <h2>{t("app.settings")}</h2>
          <form onSubmit={(e) => (e.preventDefault(), saveSettings.run(new FormData(e.currentTarget)))}>
            <label>
              {t("app.origins")}
              <textarea name="origins" rows={3} defaultValue={(s.allowed_origins ?? []).join("\n")} />
            </label>
            <p className="note">{t("app.originsNote")}</p>
            <label className="check">
              <input type="checkbox" name="require_expiry" defaultChecked={s.require_token_expiry} /> {t("app.requireExpiry")}
            </label>
            <label>
              {t("app.maxTTL")}
              <input name="max_ttl" type="number" min={60} defaultValue={s.max_user_token_ttl_s} />
            </label>
            <label>
              {t("app.clientCreation")}
              <select name="client_creation" defaultValue={s.client_channel_creation}>
                <option value="any">{t("app.clientCreation.any")}</option>
                <option value="contacts">{t("app.clientCreation.contacts")}</option>
                <option value="off">{t("app.clientCreation.off")}</option>
              </select>
            </label>
            <button type="submit" disabled={saveSettings.busy}>
              {t("app.save")}
            </button>
            <ErrorText error={saveSettings.error} />
          </form>

          <h2>{t("app.devToken")}</h2>
          <p className="note">{t("app.devTokenNote")}</p>
          <form className="row" onSubmit={(e) => (e.preventDefault(), makeToken.run(new FormData(e.currentTarget)))}>
            <label>
              {t("app.userId")}
              <input name="user_id" required maxLength={255} />
            </label>
            <button type="submit" disabled={makeToken.busy}>
              {t("app.makeToken")}
            </button>
          </form>
          <ErrorText error={makeToken.error} />
          {token && (
            <>
              <CopyValue label="Token" value={token.token} />
              <p className="note">
                {t("app.tokenExpires")}: {new Date(token.expires_at).toLocaleString()}
              </p>
            </>
          )}

          <h2>{t("app.revokeTokens")}</h2>
          <p className="note">{t("app.revokeTokensNote")}</p>
          <button type="button" onClick={() => revokeTokens.run()} disabled={revokeTokens.busy}>
            {t("app.revokeTokens")}
          </button>
          <ErrorText error={revokeTokens.error} />
        </>
      )}

      <h2>{t("app.history")}</h2>
      {history.length === 0 ? (
        <p>{t("app.historyEmpty")}</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>Revision</th>
              <th>Setting</th>
              <th>Old</th>
              <th>New</th>
              <th>By</th>
              <th>At</th>
            </tr>
          </thead>
          <tbody>
            {history.map((h, i) => (
              <tr key={i}>
                <td>{h.revision}</td>
                <td>{h.key}</td>
                <td>
                  <code>{JSON.stringify(h.old)}</code>
                </td>
                <td>
                  <code>{JSON.stringify(h.new)}</code>
                </td>
                <td>{h.changed_by}</td>
                <td>{new Date(h.at).toLocaleString()}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
  const base = `/apps/${app.id}`;
  const nav = [
    { to: base, label: t("nav.overview"), on: !section },
    { to: `${base}/policies`, label: t("nav.policies"), on: section === "policies" },
    { to: `${base}/channels`, label: t("nav.channels"), on: section === "channels" },
    ...(admin
      ? [
          { to: `${base}/webhooks`, label: t("nav.webhooks"), on: section === "webhooks" },
          { to: `${base}/hooks`, label: t("nav.hooks"), on: section === "hooks" },
        ]
      : []),
  ];
  const body =
    section === "policies" ? (
      sub ? (
        <PolicyEditorPage app={app} templateId={sub} />
      ) : (
        <PoliciesPage app={app} />
      )
    ) : section === "channels" ? (
      <ChannelsPage app={app} />
    ) : section === "webhooks" && admin ? (
      <WebhooksPage app={app} />
    ) : section === "hooks" && admin ? (
      <HooksPage app={app} />
    ) : null;
  return (
    <div className="app">
      <nav className="side" aria-label={t("nav.app")}>
        <span className="app-name">{app.name}</span>
        {nav.map((n) => (
          <Link key={n.to} to={n.to} current={n.on}>
            {n.label}
          </Link>
        ))}
      </nav>
      {body ?? overview}
    </div>
  );
}
