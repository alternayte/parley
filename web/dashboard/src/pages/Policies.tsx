import { useEffect, useState } from "react";
import {
  appHeaders,
  call,
  createPolicyTemplate,
  listPolicyPresets,
  listPolicyTemplates,
  type AppView,
  type PolicyPreset,
  type PolicyTemplateSummary,
} from "../api";
import { t } from "../copy";
import { navigate } from "../router";
import { ErrorText, Link, useAction } from "../ui";

/** Policy templates of an app, and a form that makes a new one from a preset. */
export function PoliciesPage({ app }: { app: AppView }) {
  const headers = appHeaders(app.api_key);
  const [templates, setTemplates] = useState<PolicyTemplateSummary[] | null>(null);
  const [presets, setPresets] = useState<PolicyPreset[]>([]);
  const load = useAction(async () => {
    setTemplates((await call(listPolicyTemplates({ headers }))).templates ?? []);
    setPresets((await call(listPolicyPresets({ headers }))).presets ?? []);
  });
  useEffect(() => {
    void load.run();
  }, [app.id]);
  const create = useAction(async (form: FormData) => {
    const tpl = await call(
      createPolicyTemplate({ headers, body: { name: String(form.get("name")).trim(), preset: String(form.get("preset")) } }),
    );
    navigate(`/apps/${app.id}/policies/${tpl.id}`);
  });
  const admin = app.role === "app_admin";

  return (
    <section>
      <h1>{t("policies.title")}</h1>
      <p className="sub">{t("policies.intro")}</p>
      <ErrorText error={load.error} />
      {templates === null ? (
        <p>{t("common.loading")}</p>
      ) : templates.length === 0 ? (
        <p className="note">{t("policies.empty")}</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>{t("policies.name")}</th>
              <th>{t("policies.version")}</th>
              <th>{t("policies.updated")}</th>
            </tr>
          </thead>
          <tbody>
            {templates.map((x) => (
              <tr key={x.id}>
                <td>
                  <Link to={`/apps/${app.id}/policies/${x.id}`}>{x.name}</Link>
                </td>
                <td>{x.latest_version}</td>
                <td>{new Date(x.updated_at).toLocaleString()}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {admin && (
        <>
          <h2>{t("policies.new")}</h2>
          <form className="row" onSubmit={(e) => (e.preventDefault(), create.run(new FormData(e.currentTarget)))}>
            <label>
              {t("policies.name")}
              <input name="name" required maxLength={128} />
            </label>
            <label>
              {t("policies.preset")}
              <select name="preset" key={presets.length} defaultValue="peer_review_double_blind">
                {presets.map((p) => (
                  <option key={p.name} value={p.name}>
                    {p.name.replace(/_/g, " ")}
                  </option>
                ))}
              </select>
            </label>
            <button type="submit" className="primary" disabled={create.busy}>
              {t("policies.create")}
            </button>
          </form>
          <ErrorText error={create.error} />
        </>
      )}
    </section>
  );
}
