import { useState } from "react";
import { call, createApp, type AccountOutBody, type CreatedAppOutBody } from "../api";
import { t } from "../copy";
import { CopyValue, ErrorText, Link, useAction } from "../ui";

export function AppsPage({ account, onChange }: { account: AccountOutBody; onChange: () => Promise<void> }) {
  const [created, setCreated] = useState<CreatedAppOutBody | null>(null);
  const create = useAction(async (form: FormData) => {
    const out = await call(createApp({ body: { name: String(form.get("name")).trim() } }));
    setCreated(out);
    await onChange();
  });
  const apps = account.apps ?? [];
  return (
    <section>
      <h1>{t("apps.title")}</h1>
      {created && (
        <div className="notice">
          <p>{t("apps.created")}</p>
          <CopyValue label={t("app.apiKey")} value={created.app.api_key} />
          <CopyValue label={t("app.secret")} value={created.secret} />
        </div>
      )}
      {account.instance_admin && (
        <form className="row" onSubmit={(e) => (e.preventDefault(), create.run(new FormData(e.currentTarget)), e.currentTarget.reset())}>
          <label>
            {t("apps.name")}
            <input name="name" required maxLength={100} />
          </label>
          <button type="submit" disabled={create.busy}>
            {t("apps.create")}
          </button>
        </form>
      )}
      <ErrorText error={create.error} />
      {apps.length === 0 ? (
        <p>{account.instance_admin ? t("apps.empty") : t("apps.emptyMember")}</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>{t("apps.name")}</th>
              <th>{t("app.apiKey")}</th>
              <th>{t("app.status")}</th>
              <th>{t("app.role")}</th>
            </tr>
          </thead>
          <tbody>
            {apps.map((a) => (
              <tr key={a.id}>
                <td>
                  <Link to={`/apps/${a.id}`}>{a.name}</Link>
                </td>
                <td>
                  <code>{a.api_key}</code>
                </td>
                <td>{a.status}</td>
                <td>{a.role}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}
